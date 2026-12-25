package downloader //nolint:testpackage // Exercises the internal credits endpoint with an offline transport.

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArtistCreditsTracksPagePath(t *testing.T) {
	t.Parallel()

	d := Downloader{ //nolint:exhaustruct_v5 // Only the transport is needed.
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/v1/contributors/credits", req.URL.Path)

			return &http.Response{ //nolint:exhaustruct_v5 // Status and body are sufficient.
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"totalNumberOfItems":0,"items":[]}`)),
			}, nil
		}),
	}
	for _, path := range []string{"contributors/credits", "/contributors/credits"} {
		_, _, err := d.artistCreditsTracksPage(t.Context(), "token", "US", path, "123", 0)
		require.NoError(t, err)
	}
	for _, path := range []string{"../artists", "/contributors/../../artists", "credits/%2e%2e", `credits\..\artists`} {
		_, _, err := d.artistCreditsTracksPage(t.Context(), "token", "US", path, "123", 0)
		require.ErrorContains(t, err, "invalid artist credits tracks page path")
	}
}
