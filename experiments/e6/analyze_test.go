package e6

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/experiments/harness"
)

const (
	e6RevHeader = "run_id,mode,configuration,revoked_grant_id,revocation_tx_id,revocation_block_r,revocation_block_hash,tx_index,validation_code,t_submit_ns,t_valid_ns,t_apply_ns,instance_id,probe_role,t_adopt_ns,adopt_block_h,probe_interval_ms,probe_lifetime_ms,detect_interval_ms,clock_timebase,clock_resolution_ns,clock_error_ns,status,unobserved_reason\n"
	e6ReqHeader = "run_id,mode,configuration,phase,instance_id,probe_role,seq,planned_at_ns,actual_interval_ns,submitted_at_ns,decision_at_ns,committed_at_ns,responded_at_ns,decision_at_sec,idempotency_key,request_id,challenge_id,decision_id,order_id,http_status,code,outcome,disposition,block_number,block_hash,g1_status_at_block,probe_tx_id,probe_block,probe_sent_at_ns,probe_deadline_ns,probe_sent_mono_ns,probe_checked_mono_ns,probe_deadline_mono_ns,clock_timebase,clock_resolution_ns,unobserved_reason\n"
)

func writeE6Fixture(t *testing.T, revRows, reqRows []string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run-e6-fixture")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"runId":"run-e6-fixture","experiment":"E6"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "summary.json"), []byte(`{"runId":"run-e6-fixture","status":"PASS"}`+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "revocations.csv"), []byte(e6RevHeader+strings.Join(revRows, "\n")+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "requests.csv"), []byte(e6ReqHeader+strings.Join(reqRows, "\n")+"\n"), 0o644))
	return dir
}

func TestAnalyzeE6DelayedResponseAfterOldBlockDecision(t *testing.T) {
	const base int64 = 1_700_000_000_000_000_000
	tSubmit := base + 100_000_000
	tValid := base + 200_000_000
	tApply := base + 220_000_000
	tAdopt := base + 260_000_000

	rev := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
		tSubmit, tValid, tApply, tAdopt)
	req1 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,1,%d,20000000,%d,%d,%d,%d,1700000000,k1,r1,c1,d1,o1,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,180000000,5000001000,host-utc-unix-ns,1000,",
		base+170_000_000, base+170_000_000, base+180_000_000, base+185_000_000, base+350_000_000, base, base+5_000_000_000)
	req2 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,2,%d,20000000,%d,%d,%d,%d,1700000000,k2,r2,c2,d2,o2,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,240000000,5000001000,host-utc-unix-ns,1000,",
		base+230_000_000, base+230_000_000, base+240_000_000, base+245_000_000, base+400_000_000, base, base+5_000_000_000)
	req3 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,3,%d,20000000,%d,null,null,%d,null,k3,r3,c3,,,403,ANCESTOR_INACTIVE,DENY,denied,50,hash50,REVOKED,ptx2,50,%d,%d,1000,null,5000001000,host-utc-unix-ns,1000,precheck_deny_no_decision_row",
		base+270_000_000, base+270_000_000, base+280_000_000, base+200_000_000, base+5_200_000_000)

	runDir := writeE6Fixture(t, []string{rev}, []string{req1, req2, req3})
	outDir := filepath.Join(t.TempDir(), "out")
	rep, err := Analyze(runDir, outDir)
	require.NoError(t, err)
	assert.True(t, rep.Passed)
	assert.Equal(t, 0, rep.TotalViolations)

	require.Len(t, rep.Instances, 1)
	ia := rep.Instances[0]
	assert.Equal(t, "observed", ia.WindowStatus)
	require.NotNil(t, ia.PostValidWindowMs)
	assert.InDelta(t, 40.0, *ia.PostValidWindowMs, 0.01)
	assert.Len(t, ia.DelayedResponseAfterOldBlock, 2)
	assert.Equal(t, "responded_at_ns", ia.FirstDenySource)
	assert.Equal(t, "precheck_deny_no_decision_row", ia.FirstDenyUnobservedReason)

}

func TestAnalyzeE6Violations(t *testing.T) {
	const base int64 = 1_700_000_000_000_000_000

	t.Run("allow_after_revocation_block", func(t *testing.T) {
		rev := fmt.Sprintf("run-e6-fixture,BUYER_MANDATE,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+220_000_000, base+250_000_000)
		reqBad := fmt.Sprintf("run-e6-fixture,BUYER_MANDATE,B0,probe,gw-1,probe1,1,%d,20000000,%d,%d,%d,%d,1700000000,k1,r1,c1,d1,o1,200,ALLOW,ALLOW,allowed,50,hash50,REVOKED,ptx1,50,%d,%d,1000,260000000,5000001000,host-utc-unix-ns,1000,",
			base+255_000_000, base+255_000_000, base+260_000_000, base+262_000_000, base+265_000_000, base, base+5_000_000_000)

		rep, err := Analyze(writeE6Fixture(t, []string{rev}, []string{reqBad}), filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		assert.False(t, rep.Passed)
		assert.Equal(t, 1, rep.TotalViolations)
		assert.Equal(t, "VIOLATION", rep.Instances[0].WindowStatus)
		assert.Equal(t, "allow_after_revocation_block", rep.Instances[0].Violations[0].Type)
	})

	t.Run("allow_past_probe_deadline", func(t *testing.T) {
		rev := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+220_000_000, base+6_000_000_000)
		reqExpired := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,1,%d,20000000,%d,%d,%d,%d,1700000005,k1,r1,c1,d1,o1,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,5100001000,5000001000,host-utc-unix-ns,1000,",
			base+5_090_000_000, base+5_090_000_000, base+5_100_000_000, base+5_102_000_000, base+5_105_000_000, base, base+5_000_000_000)

		rep, err := Analyze(writeE6Fixture(t, []string{rev}, []string{reqExpired}), filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		assert.False(t, rep.Passed)
		assert.Equal(t, 1, rep.TotalViolations)
		assert.Equal(t, "allow_past_probe_deadline", rep.Instances[0].Violations[0].Type)
	})
}

func TestAnalyzeE6InsufficientTimeResolutionAndMultiInstanceAggregation(t *testing.T) {
	const base int64 = 1_700_000_000_000_000_000

	t.Run("insufficient_time_resolution", func(t *testing.T) {
		rev := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-sec,1000000000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+220_000_000, base+250_000_000)
		rCoarse := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,1,%d,20000000,%d,null,null,%d,1700000000,k1,r1,c1,d1,o1,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,230000000,5000001000,host-utc-unix-sec,1000000000,",
			base+220_000_000, base+220_000_000, base+240_000_000, base, base+5_000_000_000)

		rep, err := Analyze(writeE6Fixture(t, []string{rev}, []string{rCoarse}), filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		ia := rep.Instances[0]
		assert.True(t, rep.Passed)
		assert.Equal(t, "insufficient_time_resolution", ia.WindowStatus)
		require.Len(t, ia.AmbiguousTimingSamples, 1)
		assert.True(t, ia.AmbiguousTimingSamples[0].UsedSecondLevel)
	})

	t.Run("missed_probes_and_post_valid_unobserved", func(t *testing.T) {
		rev := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+210_000_000, base+215_000_000)
		r1 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,1,%d,20000000,%d,%d,%d,%d,1700000000,k1,r1,c1,d1,o1,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,150000000,5000001000,host-utc-unix-ns,1000,",
			base+140_000_000, base+140_000_000, base+150_000_000, base+152_000_000, base+155_000_000, base, base+5_000_000_000)
		r2 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,2,%d,null,null,null,null,null,null,k2,,,,,null,,,missed,null,,,,null,null,null,null,null,null,host-utc-unix-ns,1000,missed_probe_slot",
			base+205_000_000)
		r3 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,3,%d,20000000,%d,null,null,null,null,k3,r3,c3,,,null,,,timeout,null,,,,null,null,null,null,null,null,host-utc-unix-ns,1000,execute_timeout",
			base+210_000_000, base+210_000_000)
		r4 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,gw-1,probe1,4,%d,20000000,%d,null,null,%d,null,k4,r4,c4,,,403,ANCESTOR_INACTIVE,DENY,denied,50,hash50,REVOKED,ptx2,50,%d,%d,1000,null,5000001000,host-utc-unix-ns,1000,precheck_deny_no_decision_row",
			base+225_000_000, base+225_000_000, base+230_000_000, base+200_000_000, base+5_200_000_000)

		rep, err := Analyze(writeE6Fixture(t, []string{rev}, []string{r1, r2, r3, r4}), filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		ia := rep.Instances[0]
		assert.True(t, rep.Passed)
		assert.Equal(t, "post_valid_allow_unobserved", ia.WindowStatus)
		assert.Nil(t, ia.PostValidWindowMs)
		assert.Equal(t, 4, ia.Accounting.Planned)
		assert.Equal(t, 3, ia.Accounting.Started)
		assert.Equal(t, 2, ia.Accounting.Completed)
		assert.Equal(t, 1, ia.Accounting.Missed)
		assert.Equal(t, 1, ia.Accounting.Timeout)
	})

	t.Run("multi_instance_interval_aggregation", func(t *testing.T) {
		rev1 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-1,probe1,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+210_000_000, base+215_000_000)
		rev2 := fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,%d,%d,%d,gw-2,probe2,%d,50,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,",
			base+100_000_000, base+200_000_000, base+210_000_000, base+216_000_000)

		makeReq := func(inst, role string, seq int, intervalNs int64, decNs int64) string {
			return fmt.Sprintf("run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,probe,%s,%s,%d,%d,%d,%d,%d,%d,%d,1700000000,k-%s-%d,r-%s-%d,c-%s-%d,d-%s-%d,o-%s-%d,200,ALLOW,ALLOW,allowed,49,hash49,ACTIVE,ptx1,49,%d,%d,1000,%d,5000001000,host-utc-unix-ns,1000,",
				inst, role, seq, decNs-5_000_000, intervalNs, decNs-5_000_000, decNs, decNs+1_000_000, decNs+2_000_000,
				inst, seq, inst, seq, inst, seq, inst, seq, inst, seq, base, base+5_000_000_000, decNs-base)
		}
		reqs := []string{
			makeReq("gw-1", "probe1", 1, 20_000_000, base+110_000_000),
			makeReq("gw-1", "probe1", 2, 20_000_000, base+130_000_000),
			makeReq("gw-1", "probe1", 3, 55_000_000, base+185_000_000),
			makeReq("gw-2", "probe2", 1, 20_000_000, base+110_000_000),
			makeReq("gw-2", "probe2", 2, 21_000_000, base+131_000_000),
			makeReq("gw-2", "probe2", 3, 62_000_000, base+193_000_000),
		}

		rep, err := Analyze(writeE6Fixture(t, []string{rev1, rev2}, reqs), filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		require.NotNil(t, rep.TotalAccounting.MaxIntervalMs)
		require.NotNil(t, rep.TotalAccounting.MedianIntervalMs)
		require.NotNil(t, rep.TotalAccounting.IntervalStats)
		assert.InDelta(t, 62.0, *rep.TotalAccounting.MaxIntervalMs, 0.001)
		assert.InDelta(t, 20.5, *rep.TotalAccounting.MedianIntervalMs, 0.001)
		assert.Equal(t, 6, rep.TotalAccounting.IntervalStats.Count)
	})
}

func TestAnalyzeE6RejectsInvalidNullableTimestamp(t *testing.T) {
	revocation := "run-e6-fixture,RESOURCE_PREAUTHORIZED,B0,grant-g1,tx-rev,50,hash50,0,VALID,100,200,bad-timestamp,gw-1,probe1,null,null,1000,5000,20,host-utc-unix-ns,1000,0,CONFIRMED,"
	runDir := writeE6Fixture(t, []string{revocation}, nil)
	_, err := Analyze(runDir, t.TempDir())
	require.ErrorContains(t, err, "decode revocations.csv")
	require.ErrorContains(t, err, "bad-timestamp")
}

func TestAnalyzeE6RejectsRunIDMismatch(t *testing.T) {
	const original = "run-e6-fixture"
	const foreign = "another-run"
	revocation := RevocationRow{RunID: original, InstanceID: "gw-1"}
	request := RequestRow{RunID: original, InstanceID: "gw-1", Seq: 1}

	for _, name := range []string{"requests.csv", "revocations.csv", "summary.json", DriverSummaryFile} {
		t.Run(name, func(t *testing.T) {
			dir := writeE6Fixture(t, nil, nil)
			switch name {
			case "requests.csv":
				foreignRequest := request
				foreignRequest.RunID, foreignRequest.Seq = foreign, 2
				require.NoError(t, harness.WriteCSV(filepath.Join(dir, name), []RequestRow{request, foreignRequest}))
			case "revocations.csv":
				foreignRevocation := revocation
				foreignRevocation.RunID = foreign
				require.NoError(t, harness.WriteCSV(filepath.Join(dir, name), []RevocationRow{foreignRevocation}))
			case "summary.json":
				require.NoError(t, harness.WriteJSON(filepath.Join(dir, name), harness.RunConclusion{RunID: foreign}))
			case DriverSummaryFile:
				require.NoError(t, harness.WriteJSON(filepath.Join(dir, name), DriverSummary{RunID: foreign}))
			}

			out := t.TempDir()
			_, err := Analyze(dir, out)
			require.ErrorContains(t, err, name)
			require.ErrorContains(t, err, foreign)
			require.ErrorContains(t, err, original)
			switch name {
			case "requests.csv":
				require.ErrorContains(t, err, "row 3")
			case "revocations.csv":
				require.ErrorContains(t, err, "row 2")
			}
			assert.NoFileExists(t, filepath.Join(out, "recomputed.json"))
		})
	}
}

func TestAnalyzeE6LinksRawRecordsFromOutput(t *testing.T) {
	runDir := writeE6Fixture(t, nil, nil)
	renamedDir := filepath.Join(filepath.Dir(runDir), "raw records (RP)#")
	require.NoError(t, os.Rename(runDir, renamedDir))
	out := filepath.Join(filepath.Dir(runDir), "derived", "report")
	rep, err := Analyze(renamedDir, out)
	require.NoError(t, err)
	assert.Equal(t, "run-e6-fixture", rep.SourceRunID)

	table, err := os.ReadFile(filepath.Join(out, "recomputed-table.md"))
	require.NoError(t, err)
	assert.Contains(t, string(table), "[`requests.csv`](<../../raw%20records%20%28RP%29%23/requests.csv>)")
	assert.Contains(t, string(table), rep.InputFilesSHA256["requests.csv"])
}
