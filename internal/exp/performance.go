package exp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"grad/internal/fabric"
	"grad/internal/framework"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

type uncached struct{ fabric.SnapshotSource }

func (v uncached) Verify(ctx context.Context, leaf string, now int64) (framework.VerificationResult, error) {
	view, err := v.Snapshot(ctx, leaf, now)
	return framework.VerificationResult{Snapshot: view}, err
}

type byKey struct{ client *fabric.Client }

func (v byKey) Verify(ctx context.Context, leaf string, now int64) (framework.VerificationResult, error) {
	view, err := protocol.ReadChainSnapshot(func(key string) ([]byte, error) { return v.client.Read(ctx, key) }, leaf, now)
	return framework.VerificationResult{Snapshot: view}, err
}

type centralized struct{ db *store.DB }

// openCentralized seeds a private, immutable SQLite registry for the C0 run.
func openCentralized(ctx context.Context, path string, records map[string][]byte) (centralized, error) {
	db, err := store.Open(path)
	if err != nil {
		return centralized{}, err
	}
	baseline := centralized{db: db}
	err = db.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE baseline_registry (key TEXT PRIMARY KEY, record BLOB NOT NULL)"); err != nil {
			return err
		}
		for key, raw := range records {
			if _, err := tx.ExecContext(ctx, "INSERT INTO baseline_registry VALUES (?, ?)", key, raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return centralized{}, errors.Join(err, db.Close())
	}
	return baseline, nil
}

func (v centralized) Verify(ctx context.Context, leaf string, now int64) (framework.VerificationResult, error) {
	var view protocol.VerifiedChainSnapshot
	err := v.db.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		view, err = protocol.ReadChainSnapshot(func(key string) ([]byte, error) {
			var raw []byte
			err := tx.QueryRowContext(ctx, "SELECT record FROM baseline_registry WHERE key=?", key).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			return raw, err
		}, leaf, now)
		return err
	})
	return framework.VerificationResult{Snapshot: view}, err
}

type measurement struct {
	decision                   framework.Decision
	committedTransactionMillis float64
	total                      float64
	bytes                      int
}

const performanceWarmups = 2

var comparisonHeader = []string{"configuration", "outcome", "phase", "samples", "mean_ms", "p50_ms", "p95_ms"}

func performance(ctx context.Context, app *lifecycle.App, out string, sampleCount int) (_ suiteReport, runErr error) {
	dir, err := os.MkdirTemp("", "grad-exp4-*")
	if err != nil {
		return suiteReport{}, err
	}
	defer func() { runErr = errors.Join(runErr, os.RemoveAll(dir)) }()

	task := "performance-" + protocol.GenerateNonce()[:10]
	leaf, err := app.Scene.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
	if err != nil {
		return suiteReport{}, err
	}
	view, err := app.Registry.Snapshot(ctx, leaf, time.Now().Unix())
	if err != nil {
		return suiteReport{}, err
	}
	records, err := snapshotRecords(view)
	if err != nil {
		return suiteReport{}, err
	}
	baseline, err := openCentralized(ctx, filepath.Join(dir, "c0.db"), records)
	if err != nil {
		return suiteReport{}, err
	}
	defer func() { runErr = errors.Join(runErr, baseline.db.Close()) }()
	signatures := protocol.NewSignatureCache(128)
	documents := protocol.NewDIDCache(128)
	cache := fabric.NewCachedRegistry(app.Registry, 64, func() { signatures.Clear(); documents.Clear() })
	stream, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); cache.Listen(stream, app.Registry, nil) }()
	defer func() { cancel(); <-done }()
	// The listener replays historical events. Wait for the last fixture write before warming B2.
	if err := waitUntilWithTimeout(ctx, 8*time.Second, func(context.Context) bool {
		return cache.Live() && slices.ContainsFunc(cache.Events(), func(event fabric.ChangeNotice) bool {
			return event.Change.Kind == "grant" && event.Change.ID == leaf && event.Change.Status == protocol.Active
		})
	}); err != nil {
		return suiteReport{}, fmt.Errorf("B2 event stream did not reach %s: %w", leaf, err)
	}

	comparison := [][]string{comparisonHeader}
	raw := [][]string{{"configuration", "sample", "product", "code", "state_ms", "crypto_ms", "committed_transaction_ms", "total_ms", "cache_hit", "evidence_bytes"}}
	var depthGateway procurement.Gateway
	for _, cfg := range []struct {
		name       string
		state      framework.VerificationState
		signatures *protocol.SignatureCache
		documents  *protocol.DIDCache
	}{
		{"C0", baseline, nil, nil}, {"B0", byKey{app.Registry}, nil, nil}, {"B1", uncached{app.Registry}, nil, nil},
		{"B2", cache, signatures, documents},
	} {
		db := baseline.db
		if cfg.name != "C0" {
			db, err = store.Open(filepath.Join(dir, strings.ToLower(cfg.name)+".db"))
			if err != nil {
				return suiteReport{}, err
			}
			defer func() { runErr = errors.Join(runErr, db.Close()) }()
		}
		commerce, err := procurement.NewCommerce(ctx, db)
		if err != nil {
			return suiteReport{}, err
		}
		gateway := app.Gateway
		gateway.Logger = nil
		gateway.State, gateway.Store = cfg.state, commerce
		gateway.Verifier.Cache, gateway.Verifier.Documents = cfg.signatures, cfg.documents
		if cfg.name == "B1" {
			depthGateway = gateway
		}
		samples, err := paired(ctx, app.Scene, gateway, commerce, task, cfg.name, sampleCount)
		if err != nil {
			return suiteReport{}, err
		}
		for i, m := range samples {
			product := "P1"
			if i%2 == 1 {
				product = "P2"
			}
			d := m.decision
			raw = append(raw, []string{cfg.name, strconv.Itoa(i + 1), product, d.Code, format(d.StateMillis), format(d.CryptoMillis),
				format(m.committedTransactionMillis), format(m.total), strconv.FormatBool(d.CacheHit), strconv.Itoa(m.bytes)})
		}
		comparison = append(comparison, comparisonRows(cfg.name, samples)...)
	}

	cluster := *app.Scene
	cluster.Access = depthGateway
	depths, err := depthRows(ctx, &cluster, depthGateway.Execute, depthGateway.State, task, sampleCount)
	if err != nil {
		return suiteReport{}, err
	}
	samplingMode := "paper"
	if sampleCount < minPaperSamples {
		samplingMode = "smoke"
	}
	files := []string{"comparison.csv", "depth.csv", "performance_samples.csv"}
	for i, rows := range [][][]string{comparison, depths, raw} {
		rows[0] = append(rows[0], "sampling_mode")
		for j := 1; j < len(rows); j++ {
			rows[j] = append(rows[j], samplingMode)
		}
		if err := saveCSV(out, files[i], rows); err != nil {
			return suiteReport{}, err
		}
	}
	return suiteReport{Name: "Exp-4", Rows: len(raw) + len(depths) - 2, Files: files, SamplingMode: samplingMode}, nil
}

func comparisonRows(configuration string, samples []measurement) [][]string {
	var rows [][]string
	for _, outcome := range []string{"ALLOW", protocol.PolicyDenied} {
		for _, phase := range []struct {
			name  string
			value func(measurement) float64
		}{
			{"state", func(m measurement) float64 { return m.decision.StateMillis }},
			{"crypto", func(m measurement) float64 { return m.decision.CryptoMillis }},
			{"committed_transaction", func(m measurement) float64 { return m.committedTransactionMillis }},
			{"total", func(m measurement) float64 { return m.total }},
		} {
			values := make([]float64, 0, len(samples))
			for _, sample := range samples {
				if sample.decision.Code == outcome {
					values = append(values, phase.value(sample))
				}
			}
			mean, p50, p95 := stats(values)
			rows = append(rows, []string{configuration, outcome, phase.name, strconv.Itoa(len(values)), format(mean), format(p50), format(p95)})
		}
	}
	return rows
}

type depthPaths interface {
	WalletView(context.Context, string) (procurement.WalletView, error)
	CreatePath(context.Context, string, string, int64, int, string) (string, error)
	Evidence(context.Context, string, protocol.AccessRequest, []string) (protocol.AccessEvidence, error)
}

// depthRows uses the same buyer quote request and uncached gateway for every path.
func depthRows(ctx context.Context, paths depthPaths, execute func(context.Context, protocol.AccessEvidence) (procurement.Execution, error), state framework.VerificationState, task string, sampleCount int) ([][]string, error) {
	buyer, err := paths.WalletView(ctx, "B1")
	if err != nil {
		return nil, err
	}
	depths := [][]string{{"hops", "samples", "mean_ms", "p50_ms", "p95_ms", "evidence_bytes", "observed", "identities", "certifications"}}
	for _, depth := range []int{1, 2, 4, 8} {
		id := fmt.Sprintf("%s-%d", task, depth)
		leaf, err := paths.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, depth, "B1")
		if err != nil {
			return nil, err
		}
		topology, err := state.Verify(ctx, leaf, time.Now().Unix())
		if err != nil {
			return nil, err
		}
		var elapsed []float64
		var size int
		for sample := -performanceWarmups; sample < sampleCount; sample++ {
			proof, err := paths.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: id, Action: procurement.QuoteRead,
				Attributes: map[string]any{"productId": "P1", "quantity": 1}}, nil)
			if err != nil {
				return nil, err
			}
			if proof.LeafID != leaf || len(proof.Grants) != depth {
				return nil, fmt.Errorf("%d hops: expected leaf %s, got %s with %d grants", depth, leaf, proof.LeafID, len(proof.Grants))
			}
			wire, err := protocol.MarshalCanonical(proof)
			if err != nil {
				return nil, err
			}
			start := time.Now()
			execution, err := execute(ctx, proof)
			duration := float64(time.Since(start)) / float64(time.Millisecond)
			if err := checkFunctionalQuote(id, "P1", execution, err); err != nil {
				return nil, fmt.Errorf("%d hops: %w", depth, err)
			}
			if execution.Quote.Actor != buyer.DID || execution.Decision.Actor != buyer.DID {
				return nil, fmt.Errorf("%d hops: expected quote and decision for B1", depth)
			}
			if sample >= 0 {
				elapsed = append(elapsed, duration)
				size = len(wire)
			}
		}
		mean, p50, p95 := stats(elapsed)
		depths = append(depths, []string{strconv.Itoa(depth), strconv.Itoa(len(elapsed)), format(mean), format(p50), format(p95), strconv.Itoa(size), "ALLOW",
			strconv.Itoa(len(topology.Snapshot.Identities)), strconv.Itoa(len(topology.Snapshot.Certifications))})
	}
	return depths, nil
}

type countedDIDs struct {
	protocol.DIDResolver
	lookups int
}

func (r *countedDIDs) ResolveDID(ctx context.Context, did string) ([]byte, error) {
	r.lookups++
	return r.DIDResolver.ResolveDID(ctx, did)
}

func paired(ctx context.Context, scene *procurement.Scene, gateway procurement.Gateway, orders procurement.GatewayStore, task, name string, sampleCount int) ([]measurement, error) {
	dids := countedDIDs{DIDResolver: gateway.Verifier.DIDs}
	if gateway.Verifier.Documents != nil {
		gateway.Verifier.DIDs = &dids
	}
	cluster := *scene
	cluster.Access = gateway
	var samples []measurement
	denied := make(map[string]bool)
	for sample := -performanceWarmups; sample < sampleCount; sample++ {
		for _, product := range []string{"P1", "P2"} {
			quote, err := cluster.Quote(ctx, "B1", task, product, 1)
			if err := checkFunctionalQuote(task, product, quote, err); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			evidence, err := cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: procurement.OrderCreate,
				Attributes: map[string]any{"quoteId": quote.Quote.ID}, IdempotencyKey: "bench-" + quote.Quote.ID}, nil)
			if err != nil {
				return nil, err
			}
			wire, err := protocol.MarshalCanonical(evidence)
			if err != nil {
				return nil, err
			}
			before := dids.lookups
			start := time.Now()
			execution, err := gateway.Execute(ctx, evidence)
			duration := float64(time.Since(start)) / float64(time.Millisecond)
			if err := checkFunctionalOrder(product, quote.Quote, execution, err); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			if product == "P2" {
				denied[quote.Quote.ID] = true
			}
			if sample >= 0 {
				if gateway.Verifier.Documents != nil && (!execution.Decision.CacheHit || dids.lookups != before) {
					return nil, fmt.Errorf("%s %s sample missed a warm cache: snapshot hit=%t, DID lookups=%d",
						name, product, execution.Decision.CacheHit, dids.lookups-before)
				}
				samples = append(samples, measurement{
					decision: execution.Decision, committedTransactionMillis: execution.CommittedTransactionMillis,
					total: duration, bytes: len(wire),
				})
			}
		}
	}
	if err := checkPairedOrders(ctx, orders, task, denied); err != nil {
		return nil, fmt.Errorf("%s P2: %w", name, err)
	}
	return samples, nil
}

// Read the measured configuration's own store once after all warmups and
// samples. The remote C domain has no orders from this isolated gateway.
func checkPairedOrders(ctx context.Context, store procurement.GatewayStore, task string, denied map[string]bool) error {
	audit := &procurement.Scene{Local: framework.Node{Domain: "C"}, GatewayStore: store}
	return checkDeniedOrders(ctx, audit, task, denied)
}

func snapshotRecords(view protocol.VerifiedChainSnapshot) (map[string][]byte, error) {
	raw := make(map[string][]byte)
	values := map[string]any{protocol.RootKey: view.Root, "task/" + view.Task.ID: view.Task}
	for _, grant := range view.Grants {
		values["grant/"+grant.ID] = grant
	}
	for _, row := range view.Identities {
		values["identity/"+row.DID] = row
	}
	for _, row := range view.Credentials {
		values["credential/"+row.ID] = row
	}
	for _, row := range view.Certifications {
		values["certification/"+row.ID] = row
	}
	for _, row := range view.Domains {
		values["domain/"+row.ID] = row
	}
	for key, value := range values {
		wire, err := protocol.MarshalCanonical(value)
		if err != nil {
			return nil, err
		}
		raw[key] = wire
	}
	return raw, nil
}
