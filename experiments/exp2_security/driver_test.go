package exp2security

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/experiments/runner"
)

func TestDecodeResultsAndClassifyChecks(t *testing.T) {
	events := `
{"Action":"start","Package":"grad/protocol"}
{"Action":"run","Test":"TestIdentityAuthorityBoundaries/S01"}
{"Action":"output","Test":"TestIdentityAuthorityBoundaries/S01"}
{"Action":"pass","Test":"TestIdentityAuthorityBoundaries/S01"}
{"Action":"skip","Test":"TestIdentityAuthorityBoundaries/S02"}
{"Action":"fail","Test":"TestIdentityAuthorityBoundaries/S03"}
{"Action":"pass","Test":"TestIdentityAuthorityBoundaries"}
{"Action":"fail","Package":"grad/protocol"}
`
	outcomes, err := decodeResults(strings.NewReader(events))
	require.NoError(t, err)
	require.Len(t, outcomes, 4)
	require.NotContains(t, outcomes, "")
	rows, observed := checkCases(map[string]string{
		"grad/protocol/TestIdentityAuthorityBoundaries/S01": outcomes["TestIdentityAuthorityBoundaries/S01"],
		"grad/protocol/TestIdentityAuthorityBoundaries/S02": outcomes["TestIdentityAuthorityBoundaries/S02"],
		"grad/protocol/TestIdentityAuthorityBoundaries/S03": outcomes["TestIdentityAuthorityBoundaries/S03"],
		"grad/protocol/TestIdentityAuthorityBoundaries":     outcomes["TestIdentityAuthorityBoundaries"],
	})
	require.Equal(t, []runner.Case{
		{ID: "S01", Status: runner.Pass, Code: "ASSERTIONS_PASS"},
		{ID: "S02", Status: runner.UpstreamBlocked, Code: "TEST_SKIPPED"},
		{ID: "S03", Status: runner.Fail, Code: "ASSERTIONS_FAILED"},
		{ID: "S04", Status: runner.UpstreamBlocked, Code: "TEST_UNOBSERVED"},
	}, rows[:4])
	require.Equal(t, checks[0].Evidence, observed[0].Evidence)
	require.Equal(t, "unverified", observed[1].Evidence)
	_, err = decodeResults(strings.NewReader(events + "{"))
	require.ErrorContains(t, err, "decode test event")
}
