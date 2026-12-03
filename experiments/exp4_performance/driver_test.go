package exp4performance

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDepthSamplesIncludeRootAndEveryHop(t *testing.T) {
	samples, err := sampleDepths(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, samples, 4)
	for i, depth := range []int{1, 2, 4, 8} {
		require.Equal(t, depth, samples[i].Depth)
		require.Equal(t, depth+1, samples[i].GrantCount)
		require.Positive(t, samples[i].TokenSize)
	}
}
