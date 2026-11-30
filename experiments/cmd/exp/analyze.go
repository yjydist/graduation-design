package main

import (
	"fmt"
	"io"

	"grad/experiments/e1"
	"grad/experiments/e6"
)

func runAnalyzeE1(runDir, outDir string, stdout io.Writer) error {
	report, err := e1.Analyze(runDir, outDir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s (%s): status=%s passed=%d/%d requests=%d llmSessions=%d llmToolCalls=%d reconciliationPassed=%v -> %s\n",
		report.SourceRunID, report.AnalysisVersion, report.RunStatus, report.PassedCases, report.SummaryVerdicts,
		report.CapturedGatewayRequests, report.LLMSessions, report.LLMToolCalls, report.ReconciliationPassed, outDir)
	return err
}

func runAnalyzeE6(runDir, outDir string, stdout io.Writer) error {
	rep, err := e6.Analyze(runDir, outDir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s (%s): mode=%s instances=%d planned=%d completed=%d missed=%d violations=%d delayed=%d passed=%v -> %s\n",
		rep.SourceRunID, rep.AnalysisVersion, rep.Mode, len(rep.Instances),
		rep.TotalAccounting.Planned, rep.TotalAccounting.Completed, rep.TotalAccounting.Missed,
		rep.TotalViolations, rep.TotalDelayedSamples, rep.Passed, outDir)
	return err
}
