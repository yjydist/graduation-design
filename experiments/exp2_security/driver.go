// Package exp2security runs the project's defensive authorization regressions.
package exp2security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"grad/experiments/harness"
	"grad/experiments/runner"
)

type check struct {
	ID, Goal, Package, Test, Tags, Evidence string
}

// IDs refer to the fixed acceptance conditions in 验证用例.md. A case
// without a matching paired regression remains in the report as unobserved.
var checks = []check{
	{ID: "S01", Goal: "SG1", Package: "grad/protocol", Test: "TestIdentityAuthorityBoundaries/S01", Evidence: "issuer_requires_current_domain_registration"},
	{ID: "S02", Goal: "SG1", Package: "grad/protocol", Test: "TestIdentityAuthorityBoundaries/S02", Evidence: "cross_domain_and_out_of_scope_claims_rejected"},
	{ID: "S03", Goal: "SG1", Package: "grad/protocol", Test: "TestIdentityAuthorityBoundaries/S03", Evidence: "only_direct_root_certification_accepted"},
	{ID: "S04", Goal: "SG1", Package: "grad/protocol", Test: "TestIdentityAuthorityBoundaries/S04", Evidence: "missing_or_invalid_current_certification_rejected"},
	{ID: "S05", Goal: "SG1", Package: "grad/protocol", Test: "TestEnterpriseIdentityCredentialSDJWTAndNegatives/S05", Evidence: "invalid_signature_key_and_algorithm_rejected"},
	{ID: "S06", Goal: "SG1", Package: "grad/protocol", Test: "TestEnterpriseIdentityCredentialSDJWTAndNegatives/S06", Evidence: "modified_duplicate_and_incomplete_disclosures_rejected"},
	{ID: "S07", Goal: "SG2", Package: "grad/protocol", Test: "TestAccessEvidencePackageFullVerifyAndSingleFieldTampers/S07", Evidence: "valid_holder_proof_accepted_and_unrelated_signature_rejected"},
	{ID: "S08", Goal: "SG2", Package: "grad/protocol", Test: "TestRequestBindingAndValidityBoundaries/S08", Evidence: "signed_request_fields_bound"},
	{ID: "S09", Goal: "SG2", Package: "grad/framework/testkit/document", Test: "TestDocumentChallengeConsumptionAcrossGateways", Tags: "db", Evidence: "one_decision_and_one_execution"},
	{ID: "S10", Goal: "SG2", Package: "grad/protocol", Test: "TestRequestBindingAndValidityBoundaries/S10", Evidence: "out_of_window_proof_and_expired_challenge_rejected"},
	{ID: "S11", Goal: "SG3", Package: "grad/protocol", Test: "TestGrantSignVerifyAndDelegationChain/S11", Evidence: "action_resource_and_constraint_scope_cannot_expand"},
	{ID: "S12", Goal: "SG3", Package: "grad/protocol", Test: "TestGrantSignVerifyAndDelegationChain/S12", Evidence: "minor_unit_ceiling_and_currency_preserved"},
	{ID: "S13", Goal: "SG3", Package: "grad/protocol", Test: "TestGrantSignVerifyAndDelegationChain/S13", Evidence: "validity_cannot_expand_and_depth_must_decrease"},
	{ID: "S14", Goal: "SG3", Package: "grad/protocol", Test: "TestDelegationAndAccessRequireRemainingDepth", Evidence: "no_child_beyond_depth_budget"},
	{ID: "S15", Goal: "SG3", Package: "grad/protocol", Test: "TestGrantSignVerifyAndDelegationChain/S15", Evidence: "different_parent_digest_rejected"},
	{ID: "S16", Goal: "SG3", Package: "grad/protocol", Test: "TestRequestBindingAndValidityBoundaries/S16", Evidence: "actor_must_match_leaf_grantee"},
	{ID: "S17", Goal: "SG3", Package: "grad/protocol", Test: "TestGrantSignVerifyAndDelegationChain/S17", Evidence: "issuer_credential_and_key_version_continuous"},
	{ID: "S18", Goal: "SG3", Package: "grad/protocol", Test: "TestTwoHopEvidenceVerificationByMode", Evidence: "root_authority_rejected"},
	{ID: "S19", Goal: "SG5", Package: "grad/protocol", Test: "TestRequestBindingAndValidityBoundaries/S19", Evidence: "inclusive_start_and_exclusive_deadline"},
	{ID: "S20", Goal: "SG4", Package: "grad/framework/testkit/document", Test: "TestDocumentAccessAndSecurityBoundaries", Tags: "db", Evidence: "revoked_ancestor_no_action_execution"},
	{ID: "S22", Goal: "SG5", Package: "grad/protocol", Test: "TestSignatureCacheAndStaleKeyVersion", Evidence: "stale_key_version_rejected"},
	{ID: "S91", Goal: "SG6", Package: "grad/procurement/testkit", Test: "TestProcurementOrderUsesLockedRisk", Tags: "db", Evidence: "locked_context_and_q800_order_rows_verified"},
}

type Observation struct {
	CaseID   string `csv:"case_id"`
	Goal     string `csv:"goal"`
	Package  string `csv:"package"`
	Test     string `csv:"test"`
	Evidence string `csv:"side_effect_check"`
	Status   string `csv:"status"`
}

type testEvent struct {
	Action string
	Test   string
}

// Run groups selected regression tests by package. It retains structured
// statuses only because test logs may contain transient fixture materials.
func Run(ctx context.Context, input runner.Invocation) ([]runner.Case, error) {
	type packageTests struct {
		pkg, tags string
		names     []string
	}
	var groups []packageTests
	groupIndices := make(map[[2]string]int)
	for _, check := range checks {
		if check.Test == "" {
			continue
		}
		key := [2]string{check.Package, check.Tags}
		index, exists := groupIndices[key]
		if !exists {
			index = len(groups)
			groupIndices[key] = index
			groups = append(groups, packageTests{pkg: check.Package, tags: check.Tags})
		}
		parent, _, _ := strings.Cut(check.Test, "/")
		pattern := regexp.QuoteMeta(parent)
		if !slices.Contains(groups[index].names, pattern) {
			groups[index].names = append(groups[index].names, pattern)
		}
	}

	findings := map[string]string{}
	var problems []error
	for _, group := range groups {
		args := []string{"test", "-p", "1", "-count=1", "-json", "-run", "^(" + strings.Join(group.names, "|") + ")$"}
		if group.tags != "" {
			args = append(args, "-tags", group.tags)
		}
		args = append(args, group.pkg)
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir, cmd.Stderr = input.Repository, io.Discard
		stdout, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			problems = append(problems, harness.RunFailure("security-tests", "could not start regression tests for "+group.pkg, err))
			continue
		}
		findingsInPackage, decodeErr := decodeResults(stdout)
		if decodeErr != nil {
			_, _ = io.Copy(io.Discard, stdout)
		}
		waitErr := cmd.Wait()
		for name, outcome := range findingsInPackage {
			findings[group.pkg+"/"+name] = outcome
		}
		if decodeErr != nil || waitErr != nil {
			problems = append(problems, harness.RunFailure("security-tests", "could not complete regression tests for "+group.pkg, errors.Join(decodeErr, waitErr)))
		}
	}

	rows, observations := checkCases(findings)
	problems = append(problems, harness.RunFailure("observations", "could not write security check observations",
		harness.WriteCSV(filepath.Join(input.RunDir, "boundary_checks.csv"), observations)))
	return rows, errors.Join(problems...)
}

func checkCases(findings map[string]string) ([]runner.Case, []Observation) {
	rows := make([]runner.Case, 0, len(checks))
	observations := make([]Observation, 0, len(checks))
	for _, check := range checks {
		status, evidence, code := runner.UpstreamBlocked, "unverified", "TEST_UNOBSERVED"
		switch findings[check.Package+"/"+check.Test] {
		case "pass":
			status, evidence, code = runner.Pass, check.Evidence, "ASSERTIONS_PASS"
		case "fail":
			status, code = runner.Fail, "ASSERTIONS_FAILED"
		case "skip":
			code = "TEST_SKIPPED"
		}
		rows = append(rows, runner.Case{ID: check.ID, Status: status, Code: code})
		observations = append(observations, Observation{
			CaseID: check.ID, Goal: check.Goal, Package: check.Package,
			Test: check.Test, Evidence: evidence, Status: status,
		})
	}
	return rows, observations
}

func decodeResults(src io.Reader) (map[string]string, error) {
	results := map[string]string{}
	decoder := json.NewDecoder(src)
	for {
		var event testEvent
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			return results, nil
		}
		if err != nil {
			return results, fmt.Errorf("decode test event: %w", err)
		}
		if event.Test != "" && (event.Action == "pass" || event.Action == "fail" || event.Action == "skip") {
			results[event.Test] = event.Action
		}
	}
}
