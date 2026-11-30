package e1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"

	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	platformseed "grad/platform/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

// deployment captures fields read from ledgerctl deploy JSON output.
type deployment struct {
	DeploymentID string             `json:"deploymentId"`
	Bootstrap    registry.Bootstrap `json:"bootstrap"`
	Raw          json.RawMessage    `json:"-"`
}

type seedReport struct {
	Operations []*fabric.Operation `json:"operations"`
}

func (e *e1Trial) command(ctx context.Context, output any, command string, extra ...string) error {
	args := append([]string{command, "--dir", e.config.InstanceDir}, extra...)
	cmd := exec.CommandContext(ctx, e.config.LedgerctlPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if len(raw) != 0 && output != nil {
		if decodeErr := json.Unmarshal(raw, output); decodeErr != nil {
			return fmt.Errorf("ledgerctl %s malformed JSON: %w", command, decodeErr)
		}
	}
	if err != nil {
		return fmt.Errorf("ledgerctl %s: %w: %s", command, err, e.redact(strings.TrimSpace(stderr.String())))
	}
	if d, ok := output.(*deployment); ok {
		d.Raw = raw
	}
	return nil
}

func (e *e1Trial) prepareRegistry(ctx context.Context) error {
	fx, err := platformseed.PrepareFixtures(e.instance, e.fabricDeployment, nil)
	if err != nil {
		return fmt.Errorf("prepare protocol fixtures: %w", err)
	}
	e.fixtures = *fx

	pending := map[string]*fabric.Operation{}
	for _, pair := range []struct{ domain, role string }{{"A", "U"}, {"B", "B1"}, {"C", "C"}} {
		// Use the same operation key and bytes as seed so its normal retry resumes from this step.
		if _, err := e.invoke(ctx, "seed/domain-"+pair.domain, "T", "BootstrapDomain", e.fixtures.Domains[pair.domain], "VALID"); err != nil {
			return err
		}
		op, err := e.invoke(ctx, e.runID+"/F01-pending-"+pair.domain, "registrar"+pair.domain, "RegisterIdentity", e.fixtures.Identities[pair.role], registry.ErrCodeInvalidState)
		if err != nil {
			return err
		}
		pending[pair.domain] = op
	}
	if err := e.save("F01-pending", pending); err != nil {
		return err
	}
	var raw json.RawMessage
	runErr := e.command(ctx, &raw, "seed")
	if len(raw) != 0 {
		runErr = errors.Join(runErr, e.save("seed", raw), json.Unmarshal(raw, &e.seedReport))
	}
	e.seedReport.Operations = append(e.seedReport.Operations, pending["A"], pending["B"], pending["C"])
	return runErr
}

func (e *e1Trial) invoke(ctx context.Context, label, role, method string, input any, expected string) (*fabric.Operation, error) {
	file, err := os.CreateTemp(e.config.InstanceDir, "e1-input-*.json")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	// ledgerctl hashes its compact argument, so use json.Marshal and retain the seed field order.
	data, err := json.Marshal(input)
	if err == nil {
		_, err = file.Write(data)
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	runErr := e.command(ctx, &raw, "invoke", "--key", label, "--role", role, "--method", method, "--input", file.Name())
	if len(raw) == 0 {
		return nil, runErr
	}
	e.event("operation", raw)
	var op fabric.Operation
	if err := json.Unmarshal(raw, &op); err != nil {
		return nil, errors.Join(runErr, err)
	}
	if runErr != nil {
		return &op, runErr
	}
	if expected == "VALID" && op.Status == "CONFIRMED" && op.Commit != nil && op.Commit.Code == "VALID" {
		return &op, nil
	}
	if expected != "VALID" && op.Status == "FAILED" && op.FailureCode != nil && *op.FailureCode == expected {
		return &op, nil
	}
	return &op, fmt.Errorf("%s expected %s; observed %s at %s (%s)", label, expected, op.Status, op.Stage, op.Observation)
}

func (e *e1Trial) op(ctx context.Context, label, role, method string, input any, expected string) (*fabric.Operation, error) {
	return e.invoke(ctx, e.runID+"/"+label, role, method, input, expected)
}

func (e *e1Trial) seedOperation(label string) *fabric.Operation {
	for _, op := range e.seedReport.Operations {
		if op != nil && op.Key == "seed/"+label {
			return op
		}
	}
	return nil
}

type checkResult struct {
	fabric.Point
	DeploymentID string                     `json:"deploymentId"`
	Probe        ledger.ProbeLease          `json:"probe"`
	Records      map[string]json.RawMessage `json:"records"`
}

type liveState struct {
	ledger.StateSource
	trial *e1Trial
}

func (s *liveState) AssembleSnapshot(ctx context.Context, leaf string, now time.Time) (*ledger.StateSnapshot, error) {
	if _, err := s.trial.refresh(ctx, leaf); err != nil {
		return nil, err
	}
	return s.StateSource.AssembleSnapshot(ctx, leaf, now)
}

func (e *e1Trial) refresh(ctx context.Context, leaf string) (checkResult, error) {
	if leaf == "" {
		leaf = e.fixtures.RPG2.ID
	}
	send := time.Now()
	var check checkResult
	if err := e.command(ctx, &check, "check", "--grant", leaf, "--timeout", "18s"); err != nil {
		e.event("probe_failed", e.redact(err.Error()))
		return check, registry.WrapError(protocol.ErrCodeStateUnavailable, "ledgerctl check", err)
	}
	received := time.Now()
	p := check.Probe
	duration := p.Deadline.Sub(p.SentAt)
	if check.DeploymentID != e.deployment.DeploymentID || p.TxID == "" || p.ProbeBlock > check.Number ||
		p.SentAt.Before(send) || p.SentAt.After(received) || duration != registry.ProbeLifetime ||
		p.DeadlineMonoNs-p.SentMonoNs != duration.Nanoseconds() || !received.Before(p.Deadline) {
		return check, registry.NewError(protocol.ErrCodeStateStale, "expired or foreign ledgerctl probe")
	}
	// Re-anchor wall timestamps to the driver's local monotonic clock on the same host.
	// The probe ID, relative monotonic budget and original expiry come from the subprocess.
	p.SentAt = received.Add(p.SentAt.Sub(received))
	p.Deadline = p.SentAt.Add(duration)
	e.stateProvider.SetStaticProbe(&p)
	e.event("probe", map[string]any{"case": e.caseName, "deploymentId": check.DeploymentID, "checkpoint": check.Point, "probe": p})
	return check, nil
}

func (e *e1Trial) currentView(ctx context.Context, leaf string) (*fabric.ConsistentProtocolView, error) {
	if _, err := e.refresh(ctx, leaf); err != nil {
		return nil, err
	}
	return e.stateProvider.AssembleProtocolSnapshot(ctx, leaf, time.Now())
}

func (e *e1Trial) waitApplied(ctx context.Context, block uint64) error {
	check, err := e.refresh(ctx, e.fixtures.RPG2.ID)
	if err != nil {
		return err
	}
	if check.Number < block {
		return fmt.Errorf("block %d has not been applied; current %d", block, check.Number)
	}
	return nil
}

func (e *e1Trial) rawAt(ctx context.Context, kind, id string, block uint64) ([]byte, error) {
	view := fabric.View{DB: e.database, Deployment: e.fabricDeployment}
	version, err := view.ReadAppliedVersion(ctx, registry.Key(kind, id), block)
	if err != nil || version == nil || version.Deleted {
		return nil, err
	}
	return version.Value, nil
}

func currentRecord[T any](ctx context.Context, e *e1Trial, kind, id string) (T, error) {
	var value T
	raw, err := e.rawAt(ctx, kind, id, math.MaxUint64)
	if err != nil {
		return value, err
	}
	if raw == nil {
		return value, ledger.ErrRecordNotFound
	}
	return value, json.Unmarshal(raw, &value)
}

func (e *e1Trial) absent(ctx context.Context, kind, id string) error {
	_, err := currentRecord[json.RawMessage](ctx, e, kind, id)
	if errors.Is(err, ledger.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check absence of %s/%s: %w", kind, id, err)
	}
	return fmt.Errorf("expected %s/%s absent from the Fabric view", kind, id)
}

func decodeGrantPayload(jws string) (protocol.GrantClaims, error) {
	var claims protocol.GrantClaims
	parsed, err := protocol.ParseCompactJWS(jws, protocol.TypeGrantJWS)
	if err != nil {
		return claims, err
	}
	return claims, protocol.DecodeStrictJSON(parsed.PayloadBytes, &claims)
}
