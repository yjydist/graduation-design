package exp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"grad/internal/fabric"
	"grad/internal/lifecycle"
	"grad/internal/protocol"
	"grad/internal/service"
	"grad/internal/store"
)

type uncached struct{ fabric.SnapshotSource }

func (v uncached) Verify(ctx context.Context, leaf string, now int64) (service.VerificationResult, error) {
	view, err := v.Snapshot(ctx, leaf, now)
	return service.VerificationResult{Snapshot: view}, err
}

type cached struct{ *fabric.CachedRegistry }

func (v cached) Verify(ctx context.Context, leaf string, now int64) (service.VerificationResult, error) {
	verification, err := v.CachedRegistry.Verify(ctx, leaf, now)
	return service.VerificationResult(verification), err
}

type byKey struct{ client *fabric.Client }

func (v byKey) Verify(ctx context.Context, leaf string, now int64) (service.VerificationResult, error) {
	view, err := protocol.ReadChainSnapshot(func(key string) ([]byte, error) { return v.client.Read(ctx, key) }, leaf, now)
	return service.VerificationResult{Snapshot: view}, err
}

type centralized struct{ db *sql.DB }

// openCentralized seeds a private, immutable SQLite registry for the C0 run.
func openCentralized(ctx context.Context, records map[string][]byte) (centralized, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return centralized{}, err
	}
	db.SetMaxOpenConns(1)
	baseline := centralized{db: db}
	if err := baseline.seed(ctx, records); err != nil {
		return centralized{}, errors.Join(err, db.Close())
	}
	return baseline, nil
}

func (v centralized) seed(ctx context.Context, records map[string][]byte) error {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE baseline_registry (key TEXT PRIMARY KEY, record BLOB NOT NULL)"); err != nil {
		return err
	}
	for key, raw := range records {
		if _, err := tx.ExecContext(ctx, "INSERT INTO baseline_registry VALUES (?, ?)", key, raw); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (v centralized) Verify(ctx context.Context, leaf string, now int64) (service.VerificationResult, error) {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return service.VerificationResult{}, err
	}
	defer tx.Rollback()
	view, err := protocol.ReadChainSnapshot(func(key string) ([]byte, error) {
		var raw []byte
		err := tx.QueryRowContext(ctx, "SELECT record FROM baseline_registry WHERE key=?", key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return raw, err
	}, leaf, now)
	if err != nil {
		return service.VerificationResult{}, err
	}
	return service.VerificationResult{Snapshot: view}, tx.Commit()
}

type measurement struct {
	decision service.Decision
	total    float64
	bytes    int
}

func performance(ctx context.Context, app *lifecycle.App, out string) (suiteReport, error) {
	task := "performance-" + protocol.GenerateNonce()[:10]
	leaf, err := app.Cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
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
	baseline, err := openCentralized(ctx, records)
	if err != nil {
		return suiteReport{}, err
	}
	defer baseline.db.Close()
	signatures := protocol.NewSignatureCache(128)
	cache := fabric.NewCachedRegistry(app.Registry, 64, signatures.Clear)
	stream, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); cache.Listen(stream, app.Registry, nil) }()
	defer func() { cancel(); <-done }()
	if err := waitUntilWithTimeout(ctx, 8*time.Second, func(context.Context) bool { return cache.Live() }); err != nil {
		return suiteReport{}, err
	}

	comparison := [][]string{{"configuration", "phase", "samples", "mean_ms", "p50_ms", "p95_ms"}}
	raw := [][]string{{"configuration", "sample", "product", "code", "state_ms", "crypto_ms", "transaction_ms", "total_ms", "cache_hit", "evidence_bytes"}}
	for _, cfg := range []struct {
		name  string
		state service.VerificationState
		cache *protocol.SignatureCache
	}{
		{"C0", baseline, nil}, {"B0", byKey{app.Registry}, nil}, {"B1", uncached{app.Registry}, nil}, {"B2", cached{cache}, signatures},
	} {
		db, err := store.Open(":memory:")
		if err != nil {
			return suiteReport{}, err
		}
		samples, err := paired(ctx, app, task, cfg.name, cfg.state, cfg.cache, db)
		closeErr := db.Close()
		if err != nil {
			return suiteReport{}, err
		}
		if closeErr != nil {
			return suiteReport{}, closeErr
		}
		for i, m := range samples {
			product := "P1"
			if i%2 == 1 {
				product = "P2"
			}
			d := m.decision
			raw = append(raw, []string{cfg.name, strconv.Itoa(i + 1), product, d.Code, format(d.StateMillis), format(d.CryptoMillis),
				format(d.TransactionMillis), format(m.total), strconv.FormatBool(d.CacheHit), strconv.Itoa(m.bytes)})
		}
		for _, phase := range []struct {
			name  string
			value func(measurement) float64
		}{
			{"state", func(m measurement) float64 { return m.decision.StateMillis }},
			{"crypto", func(m measurement) float64 { return m.decision.CryptoMillis }},
			{"transaction", func(m measurement) float64 { return m.decision.TransactionMillis }},
			{"total", func(m measurement) float64 { return m.total }},
		} {
			values := make([]float64, 0, len(samples))
			for _, sample := range samples {
				values = append(values, phase.value(sample))
			}
			mean, p50, p95 := stats(values)
			comparison = append(comparison, []string{cfg.name, phase.name, strconv.Itoa(len(samples)), format(mean), format(p50), format(p95)})
		}
	}

	depths := [][]string{{"hops", "samples", "mean_ms", "p50_ms", "p95_ms", "evidence_bytes", "observed"}}
	for _, depth := range []int{1, 2, 4, 8} {
		id := fmt.Sprintf("%s-%d", task, depth)
		if _, err := app.Cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, depth, "B1"); err != nil {
			return suiteReport{}, err
		}
		cluster := *app.Cluster
		gateway := app.Gateway
		gateway.Logger = nil
		gateway.State = uncached{app.Registry}
		gateway.Verifier.Cache = nil
		cluster.Access = gateway
		actor := "B1"
		want := "ALLOW"
		if depth == 1 {
			actor, want = "A1", protocol.PolicyDenied
		}
		elapsed := make([]float64, 0, 5)
		var size int
		for range 5 {
			proof, err := cluster.Evidence(ctx, actor, protocol.AccessRequest{TaskID: id, Action: protocol.QuoteRead, Product: "P1", Quantity: 1}, nil)
			if err != nil {
				return suiteReport{}, err
			}
			wire, err := protocol.MarshalCanonical(proof)
			if err != nil {
				return suiteReport{}, err
			}
			start := time.Now()
			decision, err := gateway.Execute(ctx, proof)
			elapsed = append(elapsed, float64(time.Since(start))/float64(time.Millisecond))
			if protocol.CodeOf(err) != want || decision.Decision.Code != want {
				return suiteReport{}, fmt.Errorf("%d hops: expected %s, got %s (%v)", depth, want, decision.Decision.Code, err)
			}
			size = len(wire)
		}
		mean, p50, p95 := stats(elapsed)
		depths = append(depths, []string{strconv.Itoa(depth), strconv.Itoa(len(elapsed)), format(mean), format(p50), format(p95), strconv.Itoa(size), want})
	}
	files := []string{"comparison.csv", "depth.csv", "performance_samples.csv"}
	for i, rows := range [][][]string{comparison, depths, raw} {
		if err := saveCSV(out, files[i], rows); err != nil {
			return suiteReport{}, err
		}
	}
	return suiteReport{"Exp-4", len(raw) + len(depths) - 2, files}, nil
}

func paired(ctx context.Context, app *lifecycle.App, task, name string, state service.VerificationState, cache *protocol.SignatureCache, db service.GatewayStore) ([]measurement, error) {
	gateway := app.Gateway
	gateway.Logger = nil
	gateway.State, gateway.Store, gateway.Verifier.Cache = state, db, cache
	cluster := *app.Cluster
	cluster.Access = gateway
	samples := make([]measurement, 0, 12)
	for sample := 0; sample < 7; sample++ {
		for _, product := range []string{"P1", "P2"} {
			quote, err := cluster.Quote(ctx, "B1", task, product, 1)
			if err != nil {
				return nil, err
			}
			evidence, err := cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: protocol.OrderCreate,
				QuoteID: quote.Quote.ID, IdempotencyKey: "bench-" + quote.Quote.ID}, nil)
			if err != nil {
				return nil, err
			}
			wire, err := protocol.MarshalCanonical(evidence)
			if err != nil {
				return nil, err
			}
			start := time.Now()
			execution, err := gateway.Execute(ctx, evidence)
			duration := float64(time.Since(start)) / float64(time.Millisecond)
			want := expected(product)
			if protocol.CodeOf(err) != want || execution.Decision.Code != want {
				return nil, fmt.Errorf("%s %s: expected %s, got %s (%v)", name, product, want, execution.Decision.Code, err)
			}
			if sample > 0 {
				if name == "B2" && !execution.Decision.CacheHit {
					return nil, fmt.Errorf("B2 sample missed warm snapshot")
				}
				samples = append(samples, measurement{execution.Decision, duration, len(wire)})
			}
		}
	}
	return samples, nil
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

func stats(values []float64) (mean, p50, p95 float64) {
	slices.Sort(values)
	for _, value := range values {
		mean += value
	}
	count := float64(len(values))
	return mean / count, values[int(math.Ceil(count*0.50))-1], values[int(math.Ceil(count*0.95))-1]
}

func format(value float64) string { return strconv.FormatFloat(value, 'f', 3, 64) }
