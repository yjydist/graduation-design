package e6

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"grad/experiments/harness"
)

const AnalysisVersion = "e6-analyzer/v2"

type E6Violation struct {
	Type              string `json:"type"` // allow_after_revocation_block, allow_past_probe_deadline
	InstanceID        string `json:"instanceId"`
	Seq               int64  `json:"seq"`
	DecisionID        string `json:"decisionId,omitempty"`
	BlockNumber       *int64 `json:"blockNumber,omitempty"`
	RevocationBlockR  int64  `json:"revocationBlockR"`
	DecisionAtNs      *int64 `json:"decisionAtNs,omitempty"`
	ProbeDeadlineNs   *int64 `json:"probeDeadlineNs,omitempty"`
	ProbeCheckedMono  *int64 `json:"probeCheckedMonoNs,omitempty"`
	ProbeDeadlineMono *int64 `json:"probeDeadlineMonoNs,omitempty"`
	Detail            string `json:"detail"`
}

type E6DelayedResponseSample struct {
	InstanceID          string   `json:"instanceId"`
	Seq                 int64    `json:"seq"`
	DecisionID          string   `json:"decisionId"`
	BlockNumber         int64    `json:"blockNumber"`
	RevocationBlockR    int64    `json:"revocationBlockR"`
	DecisionAtNs        int64    `json:"decisionAtNs"`
	CommittedAtNs       *int64   `json:"committedAtNs,omitempty"`
	RespondedAtNs       int64    `json:"respondedAtNs"`
	DecisionMinusValid  float64  `json:"decisionMinusValidMs"`
	ResponseMinusValid  float64  `json:"responseMinusValidMs"`
	ResponseMinusCommit *float64 `json:"responseMinusCommitMs,omitempty"`
}

type E6AmbiguousTimingSample struct {
	InstanceID      string `json:"instanceId"`
	Seq             int64  `json:"seq"`
	DecisionID      string `json:"decisionId,omitempty"`
	DecisionAtNs    int64  `json:"decisionAtNs"`
	TValidNs        int64  `json:"tValidNs"`
	DeltaNs         int64  `json:"deltaNs"`
	OrderMarginNs   int64  `json:"orderMarginNs"`
	ResolutionNs    int64  `json:"resolutionNs"`
	UsedSecondLevel bool   `json:"usedSecondLevelFallback"`
}

type E6InstanceAnalysis struct {
	InstanceID                   string                    `json:"instanceId"`
	ProbeRole                    string                    `json:"probeRole"`
	RevocationTxID               string                    `json:"revocationTxId"`
	RevocationBlockR             int64                     `json:"revocationBlockR"`
	RevocationStatus             string                    `json:"revocationStatus"`
	ProbeIntervalMs              int64                     `json:"probeIntervalMs"`
	ProbeLifetimeMs              int64                     `json:"probeLifetimeMs"`
	DetectIntervalMs             int64                     `json:"detectIntervalMs"`
	ClockTimebase                string                    `json:"clockTimebase"`
	ClockResolutionNs            int64                     `json:"clockResolutionNs"`
	ClockErrorNs                 int64                     `json:"clockErrorNs"`
	TSubmitNs                    *int64                    `json:"tSubmitNs,omitempty"`
	TValidNs                     *int64                    `json:"tValidNs,omitempty"`
	TApplyNs                     *int64                    `json:"tApplyNs,omitempty"`
	TAdoptNs                     *int64                    `json:"tAdoptNs,omitempty"`
	AdoptBlockH                  *int64                    `json:"adoptBlockH,omitempty"`
	ValidMinusSubmitMs           *float64                  `json:"validMinusSubmitMs,omitempty"`
	ApplyMinusValidMs            *float64                  `json:"applyMinusValidMs,omitempty"`
	AdoptMinusApplyMs            *float64                  `json:"adoptMinusApplyMs,omitempty"`
	LastAllowDecisionAtNs        *int64                    `json:"lastAllowDecisionAtNs,omitempty"`
	LastAllowDecisionID          string                    `json:"lastAllowDecisionId,omitempty"`
	LastAllowBlockH              *int64                    `json:"lastAllowBlockH,omitempty"`
	FirstDenyObservedAtNs        *int64                    `json:"firstDenyObservedAtNs,omitempty"`
	FirstDenySource              string                    `json:"firstDenySource,omitempty"`
	FirstDenyCode                string                    `json:"firstDenyCode,omitempty"`
	FirstDenyUnobservedReason    string                    `json:"firstDenyUnobservedReason,omitempty"`
	PostValidAllowCount          int                       `json:"postValidAllowCount"`
	PostValidWindowMs            *float64                  `json:"postValidWindowMs,omitempty"`
	PostSubmitWindowMs           *float64                  `json:"postSubmitWindowMs,omitempty"`
	WindowStatus                 string                    `json:"windowStatus"` // observed, post_valid_allow_unobserved, insufficient_time_resolution, revocation_unconfirmed, VIOLATION
	CensoringReasons             []string                  `json:"censoringReasons,omitempty"`
	Accounting                   SampleAccounting          `json:"accounting"`
	DelayedResponseAfterOldBlock []E6DelayedResponseSample `json:"delayedResponseAfterOldBlock,omitempty"`
	AmbiguousTimingSamples       []E6AmbiguousTimingSample `json:"ambiguousTimingSamples,omitempty"`
	Violations                   []E6Violation             `json:"violations,omitempty"`
	Passed                       bool                      `json:"passed"`
}

type E6RecomputedReport struct {
	AnalysisVersion     string                `json:"analysisVersion"`
	Experiment          string                `json:"experiment"`
	SourceRunID         string                `json:"sourceRunId"`
	SourceRunDir        string                `json:"sourceRunDir"`
	Mode                string                `json:"mode,omitempty"`
	Configuration       string                `json:"configuration,omitempty"`
	RevokedGrantID      string                `json:"revokedGrantId,omitempty"`
	RevocationTxID      string                `json:"revocationTxId,omitempty"`
	RevocationBlockR    int64                 `json:"revocationBlockR"`
	InputFilesSHA256    map[string]string     `json:"inputFilesSha256"`
	MissingInputFiles   []string              `json:"missingInputFiles,omitempty"`
	Instances           []*E6InstanceAnalysis `json:"instances"`
	TotalAccounting     SampleAccounting      `json:"totalAccounting"`
	TotalViolations     int                   `json:"totalViolations"`
	TotalDelayedSamples int                   `json:"totalDelayedSamples"`
	TotalAmbiguous      int                   `json:"totalAmbiguousTimingSamples"`
	Passed              bool                  `json:"passed"`
	Anomalies           []string              `json:"anomalies,omitempty"`
}

func Analyze(runDir, outDir string) (*E6RecomputedReport, error) {
	inputs, absOut, err := harness.OpenAnalysis(runDir, outDir)
	if err != nil {
		return nil, err
	}
	rep := &E6RecomputedReport{
		AnalysisVersion:  AnalysisVersion,
		Experiment:       "E6",
		SourceRunID:      filepath.Base(runDir),
		SourceRunDir:     filepath.ToSlash(runDir),
		InputFilesSHA256: inputs.Hashes,
		Passed:           true,
	}

	var manifest harness.RunIdentity
	manifestRecorded, err := inputs.JSON("manifest.json", &manifest)
	if err != nil {
		return nil, err
	}
	var conclusion harness.RunConclusion
	conclusionRecorded, err := inputs.JSON("summary.json", &conclusion)
	if err != nil {
		return nil, err
	}
	var driver DriverSummary
	driverRecorded, err := inputs.JSON(DriverSummaryFile, &driver)
	if err != nil {
		return nil, err
	}
	var recordedRunID string
	for _, record := range []struct {
		file, runID string
		present     bool
	}{
		{"manifest.json", manifest.RunID, manifestRecorded},
		{"summary.json", conclusion.RunID, conclusionRecorded},
		{DriverSummaryFile, driver.RunID, driverRecorded},
	} {
		if !record.present {
			continue
		}
		if record.runID == "" {
			return nil, fmt.Errorf("%s missing runId", record.file)
		}
		if recordedRunID == "" {
			recordedRunID = record.runID
		}
		if record.runID != recordedRunID {
			return nil, fmt.Errorf("%s has runId %q, expected %q", record.file, record.runID, recordedRunID)
		}
	}
	if recordedRunID != "" {
		rep.SourceRunID = recordedRunID
	}
	var metadata DriverMetadata
	if _, err := inputs.JSON(DriverMetadataFile, &metadata); err != nil {
		return nil, err
	}

	revRows, err := harness.ReadAnalysisCSV[RevocationRow](inputs, "revocations.csv")
	if err != nil {
		return nil, err
	}
	reqRows, err := harness.ReadAnalysisCSV[RequestRow](inputs, "requests.csv")
	if err != nil {
		return nil, err
	}

	rep.Mode = metadata.EffectiveSampling.AuthorizationMode
	rep.Configuration = metadata.EffectiveSampling.Configuration
	rep.RevokedGrantID = metadata.EffectiveSampling.RevokedGrantID
	if len(revRows) == 0 {
		rep.Passed = false
		rep.Anomalies = append(rep.Anomalies, "revocations.csv missing or empty")
	}

	reqByInstance := map[string][]RequestRow{}
	for index, r := range reqRows {
		if r.RunID != rep.SourceRunID {
			return nil, fmt.Errorf("requests.csv row %d has run_id %q, expected %q", index+2, r.RunID, rep.SourceRunID)
		}
		reqByInstance[r.InstanceID] = append(reqByInstance[r.InstanceID], r)
	}

	seenInstances := map[string]bool{}
	var accountedRows []RequestRow
	for index, rr := range revRows {
		if rr.RunID != rep.SourceRunID {
			return nil, fmt.Errorf("revocations.csv row %d has run_id %q, expected %q", index+2, rr.RunID, rep.SourceRunID)
		}
		if rr.InstanceID == "" || seenInstances[rr.InstanceID] {
			return nil, fmt.Errorf("revocations.csv has a missing or repeated gateway instance %q", rr.InstanceID)
		}
		seenInstances[rr.InstanceID] = true
		ia := analyzeInstance(rr, reqByInstance[rr.InstanceID])
		if rep.Mode == "" {
			rep.Mode = rr.Mode
		}
		if rep.Configuration == "" {
			rep.Configuration = rr.Configuration
		}
		if rep.RevokedGrantID == "" {
			rep.RevokedGrantID = rr.RevokedGrantID
		}
		if rep.RevocationTxID == "" {
			rep.RevocationTxID = rr.RevocationTxID
		}
		if rep.RevocationBlockR == 0 {
			rep.RevocationBlockR = ia.RevocationBlockR
		}
		rep.Instances = append(rep.Instances, ia)
		rep.TotalViolations += len(ia.Violations)
		rep.TotalDelayedSamples += len(ia.DelayedResponseAfterOldBlock)
		rep.TotalAmbiguous += len(ia.AmbiguousTimingSamples)
		accountedRows = append(accountedRows, reqByInstance[rr.InstanceID]...)
		delete(reqByInstance, rr.InstanceID)
		if !ia.Passed {
			rep.Passed = false
		}
	}
	rep.TotalAccounting = accountProbeRows(accountedRows)
	if driverRecorded && driver.Status == "PASS" &&
		(rep.TotalAccounting.Planned != driver.RequestAccounting.Planned ||
			rep.TotalAccounting.Completed != driver.RequestAccounting.Completed ||
			rep.TotalAccounting.Missed != driver.RequestAccounting.Missed ||
			rep.TotalAccounting.Timeout != driver.RequestAccounting.Timeout) {
		rep.Passed = false
		rep.Anomalies = append(rep.Anomalies, "driver summary request accounting differs from recorded probe slots")
	}
	if len(reqByInstance) != 0 {
		rep.Passed = false
		rep.Anomalies = append(rep.Anomalies, "requests.csv contains samples without a matching revocation observation")
	}
	if conclusion.Status == "FAIL" || conclusion.Status == "ABORTED" ||
		driver.Status == "FAIL" || driver.Status == "ABORTED" {
		rep.Passed = false
		rep.Anomalies = append(rep.Anomalies, "experiment acquisition failed or was aborted")
	}
	rep.MissingInputFiles = inputs.Missing

	sourceTable, err := inputs.SourceTable(absOut)
	if err != nil {
		return nil, err
	}
	if err := harness.WriteJSON(filepath.Join(absOut, "recomputed.json"), rep); err != nil {
		return nil, err
	}
	md := renderE6RecomputedMarkdown(rep, sourceTable)
	if err := harness.WriteAtomic(filepath.Join(absOut, "recomputed-table.md"), []byte(md), 0o644); err != nil {
		return nil, err
	}
	return rep, nil
}

func analyzeInstance(rev RevocationRow, rows []RequestRow) *E6InstanceAnalysis {
	ia := &E6InstanceAnalysis{
		InstanceID:       rev.InstanceID,
		ProbeRole:        rev.ProbeRole,
		RevocationTxID:   rev.RevocationTxID,
		RevocationStatus: rev.Status,
		ClockTimebase:    rev.ClockTimebase,
		Passed:           true,
	}
	ia.RevocationBlockR = rev.RevocationBlockR
	ia.ProbeIntervalMs = rev.ProbeIntervalMs
	ia.ProbeLifetimeMs = rev.ProbeLifetimeMs
	ia.DetectIntervalMs = rev.DetectIntervalMs
	ia.ClockResolutionNs = rev.ClockResolutionNs
	ia.ClockErrorNs = rev.ClockErrorNs
	ia.TSubmitNs = rev.TSubmitNs.Pointer()
	ia.TValidNs = rev.TValidNs.Pointer()
	ia.TApplyNs = rev.TApplyNs.Pointer()
	ia.TAdoptNs = rev.TAdoptNs.Pointer()
	ia.AdoptBlockH = rev.AdoptBlockH.Pointer()
	ia.Accounting = accountProbeRows(rows)

	if ia.TSubmitNs != nil && ia.TValidNs != nil {
		ms := nsToMs(*ia.TValidNs - *ia.TSubmitNs)
		ia.ValidMinusSubmitMs = &ms
	}
	if ia.TValidNs != nil && ia.TApplyNs != nil {
		ms := nsToMs(*ia.TApplyNs - *ia.TValidNs)
		ia.ApplyMinusValidMs = &ms
	}
	if ia.TApplyNs != nil && ia.TAdoptNs != nil {
		ms := nsToMs(*ia.TAdoptNs - *ia.TApplyNs)
		ia.AdoptMinusApplyMs = &ms
	}

	revConfirmed := ia.TValidNs != nil && ia.RevocationBlockR > 0 && (rev.ValidationCode == "" || rev.ValidationCode == "VALID")

	var lastPostSubmitAllowNs *int64

	for _, r := range rows {
		if r.Phase == "warmup" || r.Disposition == "missed" || r.Disposition == "timeout" {
			continue
		}
		seq, decisionID := r.Seq, r.DecisionID
		blockNo, hasBlock := r.BlockNumber.Value, r.BlockNumber.Valid
		decNs, hasDecNs := r.DecisionAtNs.Value, r.DecisionAtNs.Valid
		decSec, hasDecSec := r.DecisionAtSec.Value, r.DecisionAtSec.Valid
		commitNs, hasCommitNs := r.CommittedAtNs.Value, r.CommittedAtNs.Valid
		respNs, hasRespNs := r.RespondedAtNs.Value, r.RespondedAtNs.Valid
		probeDeadlineNs, hasProbeDeadlineNs := r.ProbeDeadlineNs.Value, r.ProbeDeadlineNs.Valid
		probeCheckedMono, hasProbeCheckedMono := r.ProbeCheckedMonoNs.Value, r.ProbeCheckedMonoNs.Valid
		probeDeadlineMono, hasProbeDeadlineMono := r.ProbeDeadlineMonoNs.Value, r.ProbeDeadlineMonoNs.Valid
		rowClockRes := r.ClockResolutionNs

		// Track first deny after revocation submission.
		if r.Disposition == "denied" {
			var obsNs *int64
			src := ""
			if hasDecNs {
				v := decNs
				obsNs = &v
				src = "decision_at_ns"
			} else if hasRespNs {
				v := respNs
				obsNs = &v
				src = "responded_at_ns"
			}
			if obsNs != nil && (ia.TSubmitNs == nil || *obsNs >= *ia.TSubmitNs) {
				if ia.FirstDenyObservedAtNs == nil || *obsNs < *ia.FirstDenyObservedAtNs {
					v := *obsNs
					ia.FirstDenyObservedAtNs = &v
					ia.FirstDenySource = src
					ia.FirstDenyCode = r.Code
					ia.FirstDenyUnobservedReason = r.UnobservedReason
				}
			}
			continue
		}

		if r.Disposition != "allowed" {
			continue
		}

		// Determine effective decision timestamp and resolution.
		effectiveDecNs := decNs
		usedSecondFallback := false
		sampleResNs := ia.ClockResolutionNs
		if rowClockRes > sampleResNs {
			sampleResNs = rowClockRes
		}
		if !hasDecNs && hasDecSec {
			effectiveDecNs = decSec * 1_000_000_000
			usedSecondFallback = true
			if sampleResNs < 1_000_000_000 {
				sampleResNs = 1_000_000_000
			}
		}
		hasAnyDecTime := hasDecNs || hasDecSec

		// Violation 1: ALLOW using block h >= r.
		if revConfirmed && hasBlock && blockNo >= ia.RevocationBlockR {
			bn := blockNo
			v := E6Violation{
				Type:             "allow_after_revocation_block",
				InstanceID:       ia.InstanceID,
				Seq:              seq,
				DecisionID:       decisionID,
				BlockNumber:      &bn,
				RevocationBlockR: ia.RevocationBlockR,
				Detail:           fmt.Sprintf("allowed old path at block h=%d >= r=%d", blockNo, ia.RevocationBlockR),
			}
			if hasAnyDecTime {
				dn := effectiveDecNs
				v.DecisionAtNs = &dn
			}
			ia.Violations = append(ia.Violations, v)
		}

		// Violation 2: ALLOW at or past original probe deadline (monotonic or wall clock).
		pastMono := hasProbeCheckedMono && hasProbeDeadlineMono && probeCheckedMono >= probeDeadlineMono
		pastWall := hasAnyDecTime && hasProbeDeadlineNs && effectiveDecNs >= probeDeadlineNs
		if pastMono || pastWall {
			v := E6Violation{
				Type:             "allow_past_probe_deadline",
				InstanceID:       ia.InstanceID,
				Seq:              seq,
				DecisionID:       decisionID,
				RevocationBlockR: ia.RevocationBlockR,
				Detail:           fmt.Sprintf("allowed at or after original probe deadline (pastMono=%v pastWall=%v)", pastMono, pastWall),
			}
			if hasBlock {
				bn := blockNo
				v.BlockNumber = &bn
			}
			if hasAnyDecTime {
				dn := effectiveDecNs
				v.DecisionAtNs = &dn
			}
			if hasProbeDeadlineNs {
				pd := probeDeadlineNs
				v.ProbeDeadlineNs = &pd
			}
			if hasProbeCheckedMono {
				cm := probeCheckedMono
				v.ProbeCheckedMono = &cm
			}
			if hasProbeDeadlineMono {
				dm := probeDeadlineMono
				v.ProbeDeadlineMono = &dm
			}
			ia.Violations = append(ia.Violations, v)
		}

		// Categorize delayed HTTP response after an old-block (h < r) decision.
		if revConfirmed && hasBlock && blockNo < ia.RevocationBlockR && hasDecNs && hasRespNs {
			respAfterValid := respNs >= *ia.TValidNs
			respAfterAdopt := ia.TAdoptNs != nil && respNs >= *ia.TAdoptNs
			decBeforeValid := decNs < *ia.TValidNs
			decBeforeAdopt := ia.TAdoptNs != nil && decNs < *ia.TAdoptNs
			if (respAfterValid && decBeforeValid) || (respAfterAdopt && decBeforeAdopt) {
				sample := E6DelayedResponseSample{
					InstanceID:         ia.InstanceID,
					Seq:                seq,
					DecisionID:         decisionID,
					BlockNumber:        blockNo,
					RevocationBlockR:   ia.RevocationBlockR,
					DecisionAtNs:       decNs,
					RespondedAtNs:      respNs,
					DecisionMinusValid: nsToMs(decNs - *ia.TValidNs),
					ResponseMinusValid: nsToMs(respNs - *ia.TValidNs),
				}
				if hasCommitNs {
					cn := commitNs
					sample.CommittedAtNs = &cn
					rmc := nsToMs(respNs - commitNs)
					sample.ResponseMinusCommit = &rmc
				}
				ia.DelayedResponseAfterOldBlock = append(ia.DelayedResponseAfterOldBlock, sample)
			}
		}

		if !hasAnyDecTime {
			continue
		}

		// Track last allow relative to t_submit (using decision time, never response time).
		if ia.TSubmitNs != nil && effectiveDecNs >= *ia.TSubmitNs {
			if lastPostSubmitAllowNs == nil || effectiveDecNs > *lastPostSubmitAllowNs {
				v := effectiveDecNs
				lastPostSubmitAllowNs = &v
			}
		}

		if !revConfirmed {
			continue
		}

		// Compare decision timestamp against t_valid considering clock resolution + error margin.
		orderMarginNs := sampleResNs + ia.ClockErrorNs
		deltaNs := effectiveDecNs - *ia.TValidNs
		if absInt64(deltaNs) <= orderMarginNs {
			ia.AmbiguousTimingSamples = append(ia.AmbiguousTimingSamples, E6AmbiguousTimingSample{
				InstanceID:      ia.InstanceID,
				Seq:             seq,
				DecisionID:      decisionID,
				DecisionAtNs:    effectiveDecNs,
				TValidNs:        *ia.TValidNs,
				DeltaNs:         deltaNs,
				OrderMarginNs:   orderMarginNs,
				ResolutionNs:    sampleResNs,
				UsedSecondLevel: usedSecondFallback,
			})
			continue
		}
		if deltaNs > orderMarginNs {
			ia.PostValidAllowCount++
			if ia.LastAllowDecisionAtNs == nil || effectiveDecNs > *ia.LastAllowDecisionAtNs {
				v := effectiveDecNs
				ia.LastAllowDecisionAtNs = &v
				ia.LastAllowDecisionID = decisionID
				if hasBlock {
					bn := blockNo
					ia.LastAllowBlockH = &bn
				}
			}
		}
	}

	if ia.TSubmitNs != nil && lastPostSubmitAllowNs != nil {
		ms := math.Max(0, nsToMs(*lastPostSubmitAllowNs-*ia.TSubmitNs))
		ia.PostSubmitWindowMs = &ms
	}

	// Final classification and censoring for instance.
	if !revConfirmed {
		ia.WindowStatus = "revocation_unconfirmed"
		ia.CensoringReasons = append(ia.CensoringReasons, "revocation_unconfirmed")
		ia.Passed = false
	} else if len(ia.Violations) > 0 {
		ia.WindowStatus = "VIOLATION"
		ia.Passed = false
	} else if ia.PostValidAllowCount > 0 && ia.LastAllowDecisionAtNs != nil {
		ms := math.Max(0, nsToMs(*ia.LastAllowDecisionAtNs-*ia.TValidNs))
		ia.PostValidWindowMs = &ms
		ia.WindowStatus = "observed"
		if ia.ProbeLifetimeMs > 0 && ms > float64(ia.ProbeLifetimeMs) {
			ia.CensoringReasons = append(ia.CensoringReasons, "window_exceeded_nominal_delta_state")
			ia.Passed = false
		}
	} else if len(ia.AmbiguousTimingSamples) > 0 {
		ia.WindowStatus = "insufficient_time_resolution"
		ia.CensoringReasons = append(ia.CensoringReasons, "insufficient_time_resolution")
	} else {
		ia.WindowStatus = "post_valid_allow_unobserved"
		ia.CensoringReasons = append(ia.CensoringReasons, "post_valid_allow_unobserved")
	}
	if ia.Accounting.Missed > 0 {
		ia.CensoringReasons = append(ia.CensoringReasons, fmt.Sprintf("missed_probes:%d", ia.Accounting.Missed))
	}
	if ia.Accounting.Timeout > 0 {
		ia.CensoringReasons = append(ia.CensoringReasons, fmt.Sprintf("timeouts:%d", ia.Accounting.Timeout))
	}
	if ia.TAdoptNs == nil && revConfirmed {
		ia.CensoringReasons = append(ia.CensoringReasons, "adopt_r_unobserved")
	}
	return ia
}

func renderE6RecomputedMarkdown(rep *E6RecomputedReport, sourceTable string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# E6 撤销窗口离线复算结果 (%s)\n\n", rep.SourceRunID)
	fmt.Fprintf(&b, "- 分析版本: `%s`\n", rep.AnalysisVersion)
	fmt.Fprintf(&b, "- 源运行 ID: `%s`\n", rep.SourceRunID)
	fmt.Fprintf(&b, "- 原始运行目录: `%s`\n", rep.SourceRunDir)
	fmt.Fprintf(&b, "- 根模式 / 验证配置: `%s` / `%s`\n", rep.Mode, rep.Configuration)
	fmt.Fprintf(&b, "- 撤销目标 G1: `%s`\n", rep.RevokedGrantID)
	fmt.Fprintf(&b, "- 撤销原交易 txID / 块 r: `%s` / `%d`\n", rep.RevocationTxID, rep.RevocationBlockR)
	fmt.Fprintf(&b, "- 复算判定: `passed=%v` (违规放行 %d, 旧块定案后延迟响应 %d, 时间精度不足 %d)\n",
		rep.Passed, rep.TotalViolations, rep.TotalDelayedSamples, rep.TotalAmbiguous)

	b.WriteString("\n## 实例阶段耗时与窗口汇总\n\n")
	b.WriteString("| 实例 | 探针角色 | `t_valid-t_submit` (ms) | `t_apply-t_valid` (ms) | `t_adopt-t_apply` (ms) | 确认后窗口 (ms) | 相对提交窗口 (ms) | 窗口状态 | 违规放行 | 计划/完成/漏探测/超时 | 时钟分辨率 (ns) |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, ia := range rep.Instances {
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s | %s | %s | %s | `%s` | %d | %d/%d/%d/%d | %d |\n",
			ia.InstanceID, ia.ProbeRole,
			fmtOptMs(ia.ValidMinusSubmitMs), fmtOptMs(ia.ApplyMinusValidMs), fmtOptMs(ia.AdoptMinusApplyMs),
			fmtOptMs(ia.PostValidWindowMs), fmtOptMs(ia.PostSubmitWindowMs),
			ia.WindowStatus, len(ia.Violations),
			ia.Accounting.Planned, ia.Accounting.Completed, ia.Accounting.Missed, ia.Accounting.Timeout,
			ia.ClockResolutionNs)
	}

	b.WriteString("\n## 样本对账与删失说明\n\n")
	fmt.Fprintf(&b, "- 预热样本: %d, 计划探测: %d, 启动: %d, 完成: %d, 漏探测: %d, 超时: %d, 允许: %d, 拒绝: %d, 错误: %d\n",
		rep.TotalAccounting.Warmup, rep.TotalAccounting.Planned, rep.TotalAccounting.Started, rep.TotalAccounting.Completed,
		rep.TotalAccounting.Missed, rep.TotalAccounting.Timeout, rep.TotalAccounting.Allowed, rep.TotalAccounting.Denied, rep.TotalAccounting.Error)
	for _, ia := range rep.Instances {
		if len(ia.CensoringReasons) > 0 {
			fmt.Fprintf(&b, "- `%s` 删失/缺测备注: `%s`\n", ia.InstanceID, strings.Join(ia.CensoringReasons, ", "))
		}
		if ia.FirstDenyObservedAtNs != nil {
			fmt.Fprintf(&b, "- `%s` 首次拒绝观测: `code=%s`, `source=%s`, `unobserved_reason=%s`\n",
				ia.InstanceID, ia.FirstDenyCode, ia.FirstDenySource, ia.FirstDenyUnobservedReason)
		}
	}

	b.WriteString(sourceTable)
	return b.String()
}

func nsToMs(ns int64) float64 {
	return float64(ns) / 1e6
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func fmtOptMs(v *float64) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprintf("%.3f", *v)
}
