package cache_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/cache"
)

func TestCoverCacheIsolatesCallerBuffers(t *testing.T) {
	t.Parallel()

	c := cache.New()
	t.Cleanup(c.Close)
	source := []byte{1, 2, 3}
	fetch := func() ([]byte, error) { return source, nil }

	first, err := c.Covers.Fetch(t.Context(), "cover", cache.DefaultDownloadedCoverTTL, fetch)
	require.NoError(t, err)
	source[0] = 4
	first[1] = 5

	second, err := c.Covers.Fetch(t.Context(), "cover", cache.DefaultDownloadedCoverTTL, fetch)
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2, 3}, second)
}
