package downloader //nolint:testpackage // Exercises mix metadata decoding with an offline transport.

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/cache"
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
					assert.Equal(t, "https://tidal.com/v1/pages/mix", req.URL.Scheme+"://"+req.URL.Host+req.URL.Path)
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

func TestMixArtworkFromImageCDN(t *testing.T) {
	t.Parallel()
	const address = "https://images.tidal.com/0/ENwLGNwL/example?token=test-signature"
	c := cache.New()
	t.Cleanup(c.Close)
	var requests int
	d := Downloader{ //nolint:exhaustruct_v5 // Only the transport and cover cache are needed.
		cache: c,
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requests++
			var body string
			switch req.URL.Host {
			case "tidal.com":
				body = `{"rows":[{"modules":[{"mix":{"id":"123","title":"My Mix","images":{
					"LARGE":{"url":"` + address + `","width":1500,"height":1500}
				}}}]}]}`
			case "images.tidal.com":
				require.Equal(t, address, req.URL.String())
				require.Empty(t, req.Header.Get("Authorization"))
				body = "official mix artwork"
			default:
				t.Fatalf("unexpected request host %q", req.URL.Host)
			}

			return &http.Response{ //nolint:exhaustruct_v5 // Mock the API and CDN responses.
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}
	meta, err := d.fetchMixMeta(t.Context(), "test-token", "US", "123")
	require.NoError(t, err)
	require.Equal(t, address, meta.CoverURL)
	for range 2 {
		artwork, err := d.MixCover(t.Context(), meta.CoverURL)
		require.NoError(t, err)
		require.Equal(t, "official mix artwork", string(artwork))
	}
	assert.Equal(t, 2, requests)
}

func TestMixCoverRejectsUntrustedHosts(t *testing.T) {
	t.Parallel()
	for _, address := range []string{
		"http://images.tidal.com/0/image",
		"https://images.tidal.com.example.org/0/image",
		"https://user@images.tidal.com/0/image",
	} {
		assert.False(t, validCoverURL(address))
	}
}

func TestMixCoverRedactsSignedURLOnFailure(t *testing.T) {
	t.Parallel()
	c := cache.New()
	t.Cleanup(c.Close)
	d := Downloader{ //nolint:exhaustruct_v5 // Only the transport and cover cache are needed.
		cache: c,
		transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection failed")
		}),
	}
	_, err := d.MixCover(t.Context(), "https://images.tidal.com/0/image?token=test-signature")
	require.ErrorContains(t, err, "connection failed")
	assert.NotContains(t, err.Error(), "test-signature")
}
