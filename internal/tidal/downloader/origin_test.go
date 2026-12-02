package downloader //nolint:testpackage // Exercises internal URL and authorization policy.

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAbsoluteOpenAPIURLKeepsCredentialsOnTIDAL(t *testing.T) {
	t.Parallel()

	page, err := absoluteOpenAPIURL("/tracks/123?cursor=abc")
	require.NoError(t, err)
	require.Equal(t, "https://openapi.tidal.com/v2/tracks/123?cursor=abc", page.String())

	page, err = absoluteOpenAPIURL("/v2/tracks/123?cursor=abc")
	require.NoError(t, err)
	require.Equal(t, "https://openapi.tidal.com/v2/tracks/123?cursor=abc", page.String())

	for _, target := range []string{
		"https://example.test/v2/tracks/123",
		"http://openapi.tidal.com/v2/tracks/123",
		"https://openapi.tidal.com:8443/v2/tracks/123",
		"//example.test/v2/tracks/123",
	} {
		_, err := absoluteOpenAPIURL(target)
		require.Error(t, err, target)
	}
}

func TestAuthorizeMediaRequestScopesBearer(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"https://audio.tidal.com/segment",
		"https://audio.wimpmusic.com/segment",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)
		require.NoError(t, authorizeMediaRequest(req, "test-token"))
		require.Empty(t, req.Header.Get("Authorization"))
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.tidal.com/segment", nil)
	require.NoError(t, err)
	require.NoError(t, authorizeMediaRequest(req, "test-token"))
	require.Equal(t, "Bearer test-token", req.Header.Get("Authorization"))
}
