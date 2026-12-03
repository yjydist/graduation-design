package exp2security

import (
	"fmt"
	"path/filepath"

	"grad/experiments/harness"
	"grad/experiments/runner"
)

// Analyze checks each recorded assertion against the planned test and the
// corresponding case status before publishing the table of boundary checks.
func Analyze(input *harness.AnalysisInputs, output string) error {
	var cases []runner.Case
	if _, err := input.JSON(runner.CasesFile, &cases); err != nil {
		return err
	}
	observed, err := harness.ReadAnalysisCSV[Observation](input, "boundary_checks.csv")
	if err != nil {
		return err
	}
	if len(cases) != len(checks) || len(observed) != len(checks) {
		return fmt.Errorf("expected %d boundary checks", len(checks))
	}
	byCase := make(map[string]runner.Case, len(cases))
	for _, row := range cases {
		if _, duplicate := byCase[row.ID]; duplicate {
			return fmt.Errorf("duplicate boundary case %s", row.ID)
		}
		byCase[row.ID] = row
	}
	for i, planned := range checks {
		actual := observed[i]
		current := byCase[planned.ID]
		if planned.Test == "" && (current.Status != runner.UpstreamBlocked || current.Code != "TEST_UNOBSERVED") {
			return fmt.Errorf("boundary check %s has no matching regression", planned.ID)
		}
		effect := "unverified"
		if current.Status == runner.Pass {
			effect = planned.Evidence
		}
		if !validCheckOutcome(current) || actual.CaseID != planned.ID || actual.Goal != planned.Goal || actual.Package != planned.Package ||
			actual.Test != planned.Test || actual.Status != current.Status || actual.Evidence != effect {
			return fmt.Errorf("boundary check %s disagrees with its plan or case status", planned.ID)
		}
	}
	return harness.WriteCSV(filepath.Join(output, "boundary_checks.csv"), observed)
}

func validCheckOutcome(row runner.Case) bool {
	switch row.Status {
	case runner.Pass:
		return row.Code == "ASSERTIONS_PASS"
	case runner.Fail:
		return row.Code == "ASSERTIONS_FAILED"
	case runner.UpstreamBlocked:
		return row.Code == "TEST_UNOBSERVED" || row.Code == "TEST_SKIPPED"
	default:
		return false
	}
}
