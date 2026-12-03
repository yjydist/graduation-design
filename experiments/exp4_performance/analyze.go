package exp4performance

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/experiments/runner"
)

type PhaseSummary struct {
	Group       string  `csv:"group"`
	Phase       string  `csv:"phase"`
	Count       int     `csv:"sample_count"`
	P50Ms       float64 `csv:"p50_ms"`
	P95Ms       float64 `csv:"p95_ms"`
	MedianBytes float64 `csv:"median_input_bytes"`
}

type observations struct {
	ms    []float64
	bytes []int
}

const (
	requestsFile = "baseline/requests.csv"
	writesFile   = "baseline/registry_writes.csv"
)

type missingSample struct {
	File   string `csv:"file"`
	ID     string `csv:"sample_id"`
	Reason string `csv:"reason"`
}

type requestIdentity struct{ configuration, caseID, action string }

func (id requestIdentity) String() string {
	return id.configuration + "/" + id.caseID + "/" + id.action
}

// baselineMeasurements matches the seed's plan and separates complete timings
// from missing samples. Unexpected, duplicate, or invalid rows are errors.
func baselineMeasurements(plan *baseline.Inputs, rows []baseline.RequestRow) ([]baseline.RequestRow, []missingSample, error) {
	expected := make(map[requestIdentity]bool, len(plan.Cases)*len(plan.Fixture.Actions))
	for _, c := range plan.Cases {
		for _, action := range plan.Fixture.Actions {
			expected[requestIdentity{c.Configuration, c.CaseID, action}] = false
		}
	}
	var complete []baseline.RequestRow
	var missing []missingSample
	for _, row := range rows {
		id := requestIdentity{row.Configuration, row.CaseID, row.Action}
		seen, planned := expected[id]
		if !planned || seen {
			return nil, nil, fmt.Errorf("%s: unexpected or duplicate request %s", requestsFile, id)
		}
		expected[id] = true
		var fields []string
		for _, field := range []struct {
			name  string
			valid bool
		}{
			{"started_at", row.StartedAt.Valid},
			{"finished_at", row.FinishedAt.Valid},
			{"challenge_ns", row.ChallengeNs.Valid},
			{"execute_ns", row.ExecuteNs.Valid},
			{"execute_request_bytes", row.ExecuteRequestBytes.Valid},
		} {
			if !field.valid {
				fields = append(fields, field.name)
			}
		}
		if len(fields) > 0 {
			missing = append(missing, missingSample{requestsFile, id.String(), "missing fields: " + strings.Join(fields, ", ")})
			continue
		}
		if row.FinishedAt.Value.Before(row.StartedAt.Value) || row.ChallengeNs.Value < 0 || row.ExecuteNs.Value < 0 ||
			row.ExecuteRequestBytes.Value <= 0 {
			return nil, nil, fmt.Errorf("%s: invalid timing or request size for %s", requestsFile, id)
		}
		complete = append(complete, row)
	}
	for _, c := range plan.Cases {
		for _, action := range plan.Fixture.Actions {
			id := requestIdentity{c.Configuration, c.CaseID, action}
			if !expected[id] {
				missing = append(missing, missingSample{requestsFile, id.String(), "request row missing"})
			}
		}
	}
	return complete, missing, nil
}

// registryMeasurements checks the writes made once per baseline mode when
// anchoring its task and grant path, shared by the paired access cases.
func registryMeasurements(plan *baseline.Inputs, rows []baseline.LedgerWriteSample) ([]missingSample, error) {
	type writeGroup struct{ mode, method string }
	type plannedWrites struct {
		writeGroup
		count int
	}
	var expected []plannedWrites
	counts := make(map[writeGroup]int, len(plan.Fixture.Roots)*2)
	for _, root := range plan.Fixture.Roots {
		expected = append(expected,
			plannedWrites{writeGroup{root.Mode, "RegisterTask"}, 1},
			plannedWrites{writeGroup{root.Mode, "RegisterGrant"}, len(plan.Fixture.Path)},
		)
	}
	for _, group := range expected {
		counts[group.writeGroup] = group.count
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.TxID == "" || row.TxID != strings.TrimSpace(row.TxID) ||
			row.ElapsedNs <= 0 || row.SignedProposalBytes <= 0 || row.SignedTransactionBytes <= 0 {
			return nil, fmt.Errorf("%s: invalid registry write sample for %s/%s", writesFile, row.Mode, row.Method)
		}
		if seen[row.TxID] {
			return nil, fmt.Errorf("%s: duplicate transaction ID %q", writesFile, row.TxID)
		}
		seen[row.TxID] = true
		group := writeGroup{row.Mode, row.Method}
		if counts[group] <= 0 {
			return nil, fmt.Errorf("%s: unexpected or excess registry write for %s/%s", writesFile, row.Mode, row.Method)
		}
		counts[group]--
	}
	var missing []missingSample
	for _, group := range expected {
		if remaining := counts[group.writeGroup]; remaining > 0 {
			missing = append(missing, missingSample{writesFile, group.mode + "/" + group.method,
				fmt.Sprintf("missing %d of %d registry write samples", remaining, group.count)})
		}
	}
	return missing, nil
}

func missingMeasurement(sample missingSample) error {
	return fmt.Errorf("%s: %s: %s", sample.File, sample.ID, sample.Reason)
}

// Analyze derives phase and depth tables from immutable measurements.
func Analyze(input *harness.AnalysisInputs, output string) error {
	var manifest runner.Manifest
	found, err := input.JSON("manifest.json", &manifest)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("missing manifest.json: baseline seed is unavailable")
	}
	var conclusion harness.RunConclusion
	found, err = input.JSON("summary.json", &conclusion)
	if err != nil {
		return err
	}
	if !found || (conclusion.Status != "PASS" && conclusion.Status != "FAILED") {
		return fmt.Errorf("summary.json: final run status is unavailable")
	}
	plan, err := baseline.Baseline(manifest.Seed)
	if err != nil {
		return err
	}
	requests, err := harness.ReadAnalysisCSV[baseline.RequestRow](input, requestsFile)
	if err != nil {
		return err
	}
	requests, missing, err := baselineMeasurements(plan, requests)
	if err != nil {
		return err
	}
	writes, err := harness.ReadAnalysisCSV[baseline.LedgerWriteSample](input, writesFile)
	if err != nil {
		return err
	}
	missingWrites, err := registryMeasurements(plan, writes)
	if err != nil {
		return err
	}
	missing = append(missing, missingWrites...)
	depths, err := harness.ReadAnalysisCSV[DepthSample](input, depthFile)
	if err != nil {
		return err
	}
	type key struct{ group, phase string }
	values := make(map[key]observations)
	add := func(group, phase string, ns int64, bytes int) {
		k := key{group, phase}
		samples := values[k]
		samples.ms = append(samples.ms, float64(ns)/1_000_000)
		if bytes > 0 {
			samples.bytes = append(samples.bytes, bytes)
		}
		values[k] = samples
	}
	for _, sample := range requests {
		total := sample.FinishedAt.Value.Sub(sample.StartedAt.Value).Nanoseconds()
		group := sample.Configuration + "/" + sample.Action
		add(group, "wallet_total", total, int(sample.ExecuteRequestBytes.Value))
		add(group, "challenge", sample.ChallengeNs.Value, 0)
		add(group, "gateway_execute", sample.ExecuteNs.Value, int(sample.ExecuteRequestBytes.Value))
	}
	for _, sample := range writes {
		add("on_chain/"+sample.Mode, sample.Method, sample.ElapsedNs, sample.SignedProposalBytes+sample.SignedTransactionBytes)
	}
	type depthTrial struct{ depth, trial int }
	seen := make(map[depthTrial]bool, len(depths))
	for _, sample := range depths {
		if !slices.Contains(plannedDepths[:], sample.Depth) || sample.GrantCount != sample.Depth+1 || sample.Trial <= 0 || sample.Trial > depthTrials ||
			sample.TokenSize <= 0 || sample.VerifyNs < 0 || sample.ChainNs < 0 {
			return fmt.Errorf("%s: invalid sample at depth %d trial %d", depthFile, sample.Depth, sample.Trial)
		}
		key := depthTrial{sample.Depth, sample.Trial}
		if seen[key] {
			return fmt.Errorf("%s: duplicate sample at depth %d trial %d", depthFile, sample.Depth, sample.Trial)
		}
		seen[key] = true
		group := fmt.Sprintf("depth/%d", sample.Depth)
		add(group, "signature_and_parse", sample.VerifyNs, sample.TokenSize)
		add(group, "attenuation", sample.ChainNs, 0)
	}
	for _, depth := range plannedDepths {
		for trial := 1; trial <= depthTrials; trial++ {
			if !seen[depthTrial{depth, trial}] {
				missing = append(missing, missingSample{depthFile, fmt.Sprintf("depth %d trial %d", depth, trial), "sample missing"})
			}
		}
	}
	if len(missing) > 0 {
		if conclusion.Status == "PASS" {
			return missingMeasurement(missing[0])
		}
		if err := harness.WriteCSV(filepath.Join(output, "missing-samples.csv"), missing); err != nil {
			return err
		}
	}
	keys := slices.SortedFunc(maps.Keys(values), func(a, b key) int {
		if a.group < b.group || (a.group == b.group && a.phase < b.phase) {
			return -1
		}
		if a == b {
			return 0
		}
		return 1
	})
	summaries := make([]PhaseSummary, 0, len(keys))
	for _, k := range keys {
		samples := values[k]
		slices.Sort(samples.bytes)
		medianBytes := 0.0
		if n := len(samples.bytes); n > 0 {
			medianBytes = (float64(samples.bytes[(n-1)/2]) + float64(samples.bytes[n/2])) / 2
		}
		stats := harness.ComputeLatencyStats(samples.ms)
		summaries = append(summaries, PhaseSummary{Group: k.group, Phase: k.phase, Count: len(samples.ms),
			P50Ms: stats.P50Ms, P95Ms: stats.P95Ms, MedianBytes: medianBytes})
	}
	caseErr := verifyReportedCases(input, plan, depths, conclusion.Status == "PASS")
	if caseErr != nil && conclusion.Status == "PASS" {
		return caseErr
	}
	return errors.Join(caseErr, harness.WriteCSV(filepath.Join(output, "phases.csv"), summaries))
}

// verifyReportedCases checks that the claimed outcomes agree with the paired
// baseline conclusions and the number of verified depth samples.
func verifyReportedCases(input *harness.AnalysisInputs, plan *baseline.Inputs, depths []DepthSample, passed bool) error {
	var reported []runner.Case
	found, err := input.JSON(runner.CasesFile, &reported)
	if err != nil {
		return err
	}
	if !found && passed {
		return fmt.Errorf("missing %s", runner.CasesFile)
	}
	var paired baseline.Summary
	hasBaseline, err := input.JSON("baseline/summary.json", &paired)
	if err != nil {
		return err
	}
	planned := make(map[string]baseline.Case, len(plan.Cases))
	for _, c := range plan.Cases {
		planned[c.Configuration+"-"+c.CaseID] = c
	}
	for _, c := range paired.CaseResults {
		id := c.Configuration + "-" + c.CaseID
		want, ok := planned[id]
		if !ok || c.Mode != want.Mode || c.AmountMinor != want.AmountMinor || c.ExpectedCode != want.ExpectedCode ||
			c.ExpectedStatus != want.ExpectedStatus || (c.Passed && (c.ActualCode == nil || *c.ActualCode != want.ExpectedCode ||
			c.ActualStatus == nil || *c.ActualStatus != want.ExpectedStatus)) {
			return fmt.Errorf("baseline/summary.json: invalid paired case %s", id)
		}
		delete(planned, id)
	}
	if passed && (!hasBaseline || len(planned) != 0) {
		return fmt.Errorf("baseline/summary.json: missing paired case results")
	}
	expected := make(map[string]runner.Case)
	for _, c := range append(baselineCases(paired.CaseResults), depthCases(depths)...) {
		expected[c.ID] = c
	}
	seen := make(map[string]bool, len(reported))
	for _, c := range reported {
		if want, ok := expected[c.ID]; !ok || seen[c.ID] || c != want || (passed && c.Status != runner.Pass) {
			return fmt.Errorf("%s: case %s disagrees with recorded evidence", runner.CasesFile, c.ID)
		}
		seen[c.ID] = true
	}
	for id, want := range expected {
		if !seen[id] && (passed || want.Status == runner.Pass) {
			return fmt.Errorf("%s: missing case %s", runner.CasesFile, id)
		}
	}
	return nil
}
