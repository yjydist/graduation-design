// Package exp4performance measures ledger registration, signed access, and delegation depth.
package exp4performance

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/experiments/runner"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	depthFile   = "depth_samples.csv"
	depthTrials = 50
)

var plannedDepths = [...]int{1, 2, 4, 8}

type DepthSample struct {
	Depth      int   `csv:"depth"`
	GrantCount int   `csv:"grant_count"`
	Trial      int   `csv:"trial"`
	TokenSize  int   `csv:"signed_token_bytes"`
	VerifyNs   int64 `csv:"verify_ns"`
	ChainNs    int64 `csv:"attenuation_ns"`
}

func Run(ctx context.Context, input runner.Invocation) ([]runner.Case, error) {
	if input.InstanceDir == "" {
		return nil, harness.RunFailure("fabric-setup", "--instance is required for the paired baseline", errors.New("missing instance"))
	}
	if input.BasePort != 0 {
		logPath := filepath.Join(input.RunDir, "fabric.log")
		if err := harness.FabricNetworkCmd(ctx, input.Repository, "rebuild", input.InstanceDir, input.BasePort, logPath); err != nil {
			return nil, harness.RunFailure("fabric-start", "could not start the isolated Fabric network", err)
		}
	}
	run, err := baseline.Run(ctx, baseline.Options{
		Dir: input.InstanceDir, OutDir: filepath.Join(input.RunDir, "baseline"),
		C0Database: "baseline_" + registry.Digest([]byte(input.RunID))[:20], Seed: input.Seed,
		RequestTimeout: baseline.DefaultRequestTimeout, Timeout: baseline.DefaultTimeout,
	})
	var outcomes []runner.Case
	if run != nil {
		outcomes = baselineCases(run.Summary.CaseResults)
	}
	if err != nil {
		return outcomes, harness.RunFailure("paired-baseline", "could not complete paired baseline measurement", err)
	}
	if err := checkBaselineMeasurements(input.RunDir, input.Seed); err != nil {
		return outcomes, harness.RunFailure("paired-baseline", "baseline measurements are incomplete or invalid", err)
	}
	samples, err := sampleDepths(ctx, depthTrials)
	writeErr := harness.WriteCSV(filepath.Join(input.RunDir, depthFile), samples)
	if writeErr == nil {
		outcomes = append(outcomes, depthCases(samples)...)
	} else {
		outcomes = append(outcomes, depthCases(nil)...)
	}
	return outcomes, errors.Join(harness.RunFailure("depth-sampling", "could not measure verification at all planned depths", err),
		harness.RunFailure("observations", "could not write depth samples", writeErr))
}

func baselineCases(results []baseline.CaseResult) []runner.Case {
	cases := make([]runner.Case, 0, len(results))
	for _, result := range results {
		status, code := runner.Fail, "BASELINE_MISMATCH"
		if result.Passed {
			status, code = runner.Pass, "BASELINE_MATCH"
		} else if result.ActualCode == nil {
			status, code = runner.UpstreamBlocked, "BASELINE_UNOBSERVED"
		}
		cases = append(cases, runner.Case{ID: result.Configuration + "-" + result.CaseID, Status: status, Code: code})
	}
	return cases
}

func depthCases(samples []DepthSample) []runner.Case {
	counts := make(map[int]int)
	for _, sample := range samples {
		counts[sample.Depth]++
	}
	cases := make([]runner.Case, 0, len(plannedDepths))
	for _, depth := range plannedDepths {
		status, code := runner.UpstreamBlocked, "DEPTH_UNOBSERVED"
		if counts[depth] == depthTrials {
			status, code = runner.Pass, "VERIFY_PASS"
		}
		cases = append(cases, runner.Case{ID: fmt.Sprintf("depth-%d", depth), Status: status, Code: code})
	}
	return cases
}

func checkBaselineMeasurements(dir string, seed int) error {
	plan, err := baseline.Baseline(seed)
	if err != nil {
		return err
	}
	requests, err := harness.ReadCSV[baseline.RequestRow](filepath.Join(dir, requestsFile))
	if err != nil {
		return err
	}
	_, missing, err := baselineMeasurements(plan, requests)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return missingMeasurement(missing[0])
	}
	writes, err := harness.ReadCSV[baseline.LedgerWriteSample](filepath.Join(dir, writesFile))
	if err != nil {
		return err
	}
	missing, err = registryMeasurements(plan, writes)
	if err == nil && len(missing) > 0 {
		return missingMeasurement(missing[0])
	}
	return err
}

type signedGrant struct {
	compact, keyID string
	public         *ecdsa.PublicKey
}

func sampleDepths(ctx context.Context, rounds int) ([]DepthSample, error) {
	var samples []DepthSample
	for _, depth := range plannedDepths {
		grants, err := signedDepth(depth)
		if err != nil {
			return samples, err
		}
		parsed := make([]*protocol.ParsedGrant, len(grants))
		tokenBytes := 0
		for _, grant := range grants {
			tokenBytes += len(grant.compact)
		}
		for n := 0; n < rounds; n++ {
			if err := ctx.Err(); err != nil {
				return samples, err
			}
			start := time.Now()
			for index, grant := range grants {
				value, err := protocol.ParseAndVerifyGrant(grant.compact, grant.public, grant.keyID)
				if err != nil {
					return samples, err
				}
				parsed[index] = value
			}
			verifyNs := time.Since(start).Nanoseconds()
			start = time.Now()
			if err := protocol.VerifyGrantChain(parsed); err != nil {
				return samples, err
			}
			samples = append(samples, DepthSample{Depth: depth, GrantCount: len(grants), Trial: n + 1, TokenSize: tokenBytes, VerifyNs: verifyNs, ChainNs: time.Since(start).Nanoseconds()})
		}
	}
	return samples, nil
}

func signedDepth(depth int) ([]signedGrant, error) {
	const prefix = "paired-depth-verification"
	ref := func(name string) string { return registry.Digest([]byte(prefix + ":" + name)) }
	did := func(n int) string { return fmt.Sprintf("did:web:sample.example.test:actor-%d", n) }
	credential := func(n int) string { return fmt.Sprintf("urn:grad:credential:depth-%d", n) }
	root := ref("grant-0")
	signed := make([]signedGrant, 0, depth+1)
	var priorID, priorDigest string
	for n := 0; n <= depth; n++ {
		id := ref(fmt.Sprintf("grant-%d", n))
		key, err := protocol.GenerateP256Key()
		if err != nil {
			return nil, err
		}
		claims := protocol.GrantClaims{
			ID: id, DeploymentID: ref("deployment"), RootID: root,
			TaskID: ref("task"), TaskSpecDigest: ref("scope"), AuthorizationMode: registry.ModeResourcePreauth,
			PrincipalDomain: "A", ResourceID: ref("resource"), Issuer: did(n), Grantee: did(n + 1),
			IssuerKeyVersion: 1, GranteeKeyVersion: 1, IssuerCredentialID: credential(n), GranteeCredentialID: credential(n + 1),
			Resources: []string{domain.OrdersURI}, Actions: []string{domain.OrderCreate}, Audiences: []string{"https://sample.example.test"},
			Constraints: protocol.Constraints{}, NBF: 1700000000, EXP: 1700003600, RemainingDepth: uint8(depth - n),
		}
		if n > 0 {
			claims.ParentID, claims.ParentDigest = &priorID, &priorDigest
		}
		keyID := did(n) + "#key-1"
		raw, digest, err := protocol.SignGrant(key, keyID, &claims)
		if err != nil {
			return nil, err
		}
		signed = append(signed, signedGrant{compact: raw, keyID: keyID, public: &key.PublicKey})
		priorID, priorDigest = id, digest
	}
	return signed, nil
}
