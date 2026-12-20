package exp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

type scenarioWallet struct {
	functionalWallet
	revoked string
}

func (w *scenarioWallet) WalletView(_ context.Context, actor string) (procurement.WalletView, error) {
	return procurement.WalletView{Actor: actor, DID: "did:" + actor}, nil
}

func (w *scenarioWallet) GrantStatus(_ context.Context, id, status string) error {
	if len(w.paths) == 0 || id != w.paths[len(w.paths)-1]+"-G1" || status != protocol.Revoked {
		return fmt.Errorf("unexpected revocation %s %s", id, status)
	}
	w.revoked = id
	return nil
}

func (w *scenarioWallet) Quote(ctx context.Context, actor, task, product string, qty int64) (procurement.Execution, error) {
	if task+"-G1" == w.revoked {
		return procurement.Execution{}, protocol.Reject(protocol.AncestorInactive, w.revoked)
	}
	return w.functionalWallet.Quote(ctx, actor, task, product, qty)
}

func TestScenarioRunCreatesBothPathsFromAnEmptyWallet(t *testing.T) {
	var w scenarioWallet
	var out strings.Builder
	if err := Demonstrate(t.Context(), &w, &out); err != nil {
		t.Fatal(err)
	}
	if len(w.paths) != 2 || len(w.calls) != 8 {
		t.Fatalf("paths %v, purchase calls %v", w.paths, w.calls)
	}
	for i, mode := range []string{protocol.ResourcePreauth, protocol.DomainAuthority} {
		for _, result := range []string{"P1 80000 分 ALLOW", "P2 120000 分 POLICY_DENIED", w.paths[i] + "-G1 ANCESTOR_INACTIVE"} {
			if !strings.Contains(out.String(), mode+" "+result) {
				t.Errorf("missing %s %s in %q", mode, result, out.String())
			}
		}
	}
}

const probeDelegate = "did:A1"

// Only registered domains and identities are available. No business task exists.
type probeLedger struct {
	records map[string]any
	tasks   []protocol.Task
}

func probeIdentity(did, domain, status string) protocol.Identity {
	return protocol.Identity{ApplicationKey: protocol.ApplicationKey{DID: did}, Domain: domain, State: protocol.State{Status: status}}
}

func newProbeLedger() *probeLedger {
	active := protocol.State{Status: protocol.Active}
	return &probeLedger{records: map[string]any{
		"domain/A":                  protocol.Domain{ID: "A", State: active, Authorities: map[string]string{procurement.PurchaseScope: "did:A0"}},
		"domain/C":                  protocol.Domain{ID: "C", State: active, Authorities: map[string]string{procurement.PurchaseScope: "did:C0"}},
		"identity/" + probeDelegate: probeIdentity(probeDelegate, "A", protocol.Active),
	}}
}

func (l *probeLedger) Read(_ context.Context, key string) ([]byte, error) {
	if record, ok := l.records[key]; ok {
		return protocol.MarshalCanonical(record)
	}
	return nil, protocol.Reject(protocol.PathInvalid, key)
}

func (l *probeLedger) Submit(_ context.Context, method string, input any) ([]byte, error) {
	if method != "RegisterTask" {
		return nil, fmt.Errorf("unexpected probe write %s", method)
	}
	l.tasks = append(l.tasks, input.(protocol.Task))
	return nil, nil
}

func (*probeLedger) Height(context.Context) (uint64, error) {
	return 0, errors.New("unexpected height query")
}

func TestFaultProbeRegistersOnlyOnLedger(t *testing.T) {
	for _, status := range []string{protocol.Active, protocol.Suspended, protocol.Revoked, "withdrawn"} {
		t.Run(status, func(t *testing.T) {
			ledger := newProbeLedger()
			if status == "withdrawn" {
				ledger.records["domain/A"] = protocol.Domain{ID: "A", State: protocol.State{Status: protocol.Active}}
			} else {
				ledger.records["identity/did:A0"] = probeIdentity("did:A0", "A", status)
			}
			checkProbeRegistration(t, ledger)
		})
	}
}

func checkProbeRegistration(t *testing.T, ledger *probeLedger) {
	t.Helper()
	var out strings.Builder
	var commands []string
	interrupted := errors.New("stop after first probe")
	compose := func(ctx context.Context, args ...string) error {
		commands = append(commands, strings.Join(args, " "))
		if commands[len(commands)-1] == "stop orderer-c" {
			return interrupted
		}
		return nil
	}
	err := faultTolerance(t.Context(), ledger, &scenarioWallet{}, compose, &out)
	if !errors.Is(err, interrupted) || len(ledger.tasks) != 1 ||
		!slices.Equal(commands, []string{"stop orderer-d", "stop orderer-c", "start orderer-d orderer-c"}) {
		t.Fatalf("unexpected drill: %v, %v, %v", ledger.tasks, commands, err)
	}
	task := ledger.tasks[0]
	if !strings.HasPrefix(task.ID, "bft-single-") || !strings.Contains(out.String(), task.ID) ||
		task.Mode != protocol.ResourcePreauth || task.PrincipalDomain != "A" || task.Delegate != probeDelegate ||
		task.ResourceDomain != "C" || task.ResourceOwner != "did:C0" || task.AuthorityScope != procurement.PurchaseScope ||
		!task.Rights.Valid() || !task.Window.Current(time.Now().Unix()) || task.State != (protocol.State{}) {
		t.Fatalf("invalid registration: %+v", task)
	}
}

func TestFaultProbeValidatesRegistrationBeforeOutage(t *testing.T) {
	const identity = "identity/" + probeDelegate
	inactive := protocol.State{Status: protocol.Suspended}
	for _, tc := range []struct {
		name, key string
		record    any
	}{
		{"missing A1", identity, nil},
		{"suspended A1", identity, probeIdentity(probeDelegate, "A", protocol.Suspended)},
		{"revoked A1", identity, probeIdentity(probeDelegate, "A", protocol.Revoked)},
		{"wrong DID", identity, probeIdentity("did:A0", "A", protocol.Active)},
		{"wrong domain", identity, probeIdentity(probeDelegate, "B", protocol.Active)},
		{"inactive A", "domain/A", protocol.Domain{ID: "A", State: inactive}},
		{"inactive C", "domain/C", protocol.Domain{ID: "C", State: inactive, Authorities: map[string]string{procurement.PurchaseScope: "did:C0"}}},
		{"missing C authority", "domain/C", protocol.Domain{ID: "C", State: protocol.State{Status: protocol.Active}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := newProbeLedger()
			if tc.record == nil {
				delete(ledger.records, tc.key)
			} else {
				ledger.records[tc.key] = tc.record
			}
			compose := func(_ context.Context, args ...string) error {
				t.Errorf("unexpected Compose call %v", args)
				return errors.New("invalid registration")
			}
			if err := faultTolerance(t.Context(), ledger, &scenarioWallet{}, compose, &strings.Builder{}); err == nil || len(ledger.tasks) != 0 {
				t.Fatalf("unexpected registrations %v, error %v", ledger.tasks, err)
			}
		})
	}
}
