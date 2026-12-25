package downloader //nolint:testpackage // Exercises mix metadata decoding with an offline transport.

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchMixMetaArtwork(t *testing.T) {
	t.Parallel()
	const (
		large = "https://resources.tidal.com/images/large/1500x1500.jpg"
		small = "https://resources.tidal.com/images/small/320x320.jpg"
	)
	for _, tc := range []struct {
		name, body, cover string
	}{
		{
			name: "nested mix",
			body: `{"rows":[{"modules":[{"mix":{"id":"123","title":"My Mix","images":{
				"SMALL":{"url":"` + small + `","width":320,"height":320},
				"LARGE":{"url":"` + large + `","width":1500,"height":1500}
			}}}]}]}`,
			cover: large,
		},
		{
			name:  "large URL without dimensions",
			body:  `{"title":"My Mix","rows":[{"modules":[{"mix":{"images":{"LARGE":{"url":"` + large + `"}}}}]}]}`,
			cover: large,
		},
		{
			name: "other modules and invalid image",
			body: `{"title":"My Mix","rows":[{"modules":[{},{"mix":{"id":"other","images":{
				"LARGE":{"url":"` + large + `","width":1500,"height":1500}
			}}},{"mix":{"id":"123","images":{
				"LARGE":{"url":"https://example.org/cover.jpg","width":1500,"height":1500},
				"SMALL":{"url":"` + small + `","width":320,"height":320}
			}}}]}]}`,
			cover: small,
		},
		{
			name:  "top level fallback",
			body:  `{"title":"My Mix","mixImages":[{"url":"` + small + `","width":320,"height":320}]}`,
			cover: small,
		},
		{
			name:  "missing artwork",
			body:  `{"title":"My Mix","rows":[]}`,
			cover: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests int
			d := Downloader{ //nolint:exhaustruct_v5 // Only the transport is needed.
				transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requests++
					assert.Equal(t, "https://listen.tidal.com/v1/pages/mix", req.URL.Scheme+"://"+req.URL.Host+req.URL.Path)
					assert.Equal(t, "123", req.URL.Query().Get("mixId"))
					assert.Equal(t, "Bearer test-token", req.Header.Get("Authorization"))

					return &http.Response{ //nolint:exhaustruct_v5 // Mock the API response.
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(tc.body)),
					}, nil
				}),
			}
			meta, err := d.fetchMixMeta(t.Context(), "test-token", "US", "123")
			require.NoError(t, err)
			assert.Equal(t, "My Mix", meta.Title)
			assert.Equal(t, tc.cover, meta.CoverURL)
			assert.Equal(t, 1, requests)
		})
	}
}
