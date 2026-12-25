//nolint:exhaustruct_v5 // The fixtures provide only metadata used in headers.
package tidal //nolint:testpackage // Constructs a client with fixture storage and an offline CDN transport.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/tidal/downloader"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const playlistTitle = "Playlist"

type coverTransport func(*http.Request) (*http.Response, error)

func (f coverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDownloadHeaderUsesRequestedResource(t *testing.T) {
	t.Parallel()
	directory := fs.DownloadsDirFrom(t.TempDir())
	release := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	track := directory.Track("12")
	trackMeta := types.Track{
		Title: "The Track", CoverID: "track-cover", Duration: 203,
		Artists: []types.TrackArtist{{Name: "Track Artist", Type: types.ArtistTypeMain}},
	}
	require.NoError(t, track.InfoFile.Write(types.StoredTrack{Track: trackMeta, ReleaseDate: release}))
	require.NoError(t, track.Cover.Write([]byte("track artwork")))

	album := directory.Album("34")
	require.NoError(t, album.InfoFile.Write(types.StoredAlbum{
		Title: "One Track Album", Artist: "Album Artist", CoverID: "album-cover", ReleaseDate: release,
		VolumeTrackIDs: [][]string{{"12"}}, TrackCount: 1, Duration: 203,
	}))
	require.NoError(t, album.Cover.Write([]byte("album artwork")))

	playlist := directory.Playlist("playlist")
	require.NoError(t, playlist.InfoFile.Write(types.StoredPlaylist{
		Title: playlistTitle, Creator: "Curator", TrackIDs: []string{"12"},
		CoverID: "playlist-cover", TrackCount: 1, Duration: 203,
	}))

	dataCache := cache.New()
	t.Cleanup(dataCache.Close)
	var requests int
	transport := coverTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		const want = "https://resources.tidal.com/images/playlist/cover/1080x1080.jpg"
		if req.URL.String() != want {
			return nil, fmt.Errorf("unexpected cover URL %s", req.URL)
		}

		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("playlist artwork"))}, nil
	})
	dl := downloader.New(directory, config.Downloader{}, nil, dataCache, transport)
	client := Client{DownloadsDirFs: directory, dl: dl}
	for _, tc := range []struct {
		link types.Link
		meta HeaderMetadata
		art  string
	}{
		{
			link: types.Link{Kind: types.LinkKindTrack, ID: "12"},
			meta: HeaderMetadata{Title: "The Track", Byline: "Track Artist", Year: 2025, Duration: 203},
			art:  "track artwork",
		},
		{
			link: types.Link{Kind: types.LinkKindAlbum, ID: "34"},
			meta: HeaderMetadata{Title: "One Track Album", Byline: "Album Artist", Year: 2025, TrackCount: 1, Duration: 203},
			art:  "album artwork",
		},
		{
			link: types.Link{Kind: types.LinkKindPlaylist, ID: "playlist"},
			meta: HeaderMetadata{Title: playlistTitle, Byline: "Curator", TrackCount: 1, Duration: 203},
			art:  "playlist artwork",
		},
	} {
		for range 2 {
			meta, artwork, err := client.DownloadHeader(t.Context(), tc.link)
			require.NoError(t, err)
			assert.Equal(t, tc.meta, meta)
			assert.Equal(t, tc.art, string(artwork))
		}
	}
	assert.Equal(t, 1, requests, "use the saved track/album covers and the existing CDN cache for playlist art")
}

func TestPlaylistHeaderUsesPublishedArtwork(t *testing.T) {
	t.Parallel()
	const (
		page    = "https://tidal.com/playlist/123"
		artwork = "https://resources.tidal.com/images/official/1080x1080.jpg"
	)
	for _, tc := range []struct {
		name, coverID, imageURL string
		wantRequests            []string
	}{
		{
			name: "missing squareImage", coverID: "", imageURL: artwork,
			wantRequests: []string{page, artwork},
		},
		{
			name: "missing CDN variant", coverID: "old", imageURL: artwork,
			wantRequests: []string{"https://resources.tidal.com/images/old/1080x1080.jpg", page, artwork},
		},
		{
			name: "foreign image", coverID: "", imageURL: "https://example.org/cover.jpg",
			wantRequests: []string{page},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := fs.DownloadsDirFrom(t.TempDir())
			require.NoError(t, dir.Playlist("123").InfoFile.Write(types.StoredPlaylist{
				Title: playlistTitle, CoverID: tc.coverID, TrackIDs: []string{"456"},
			}))
			dataCache := cache.New()
			t.Cleanup(dataCache.Close)
			var requests []string
			transport := coverTransport(func(req *http.Request) (*http.Response, error) {
				assert.Empty(t, req.Header.Get("Authorization"))
				requests = append(requests, req.URL.String())
				status := http.StatusOK
				var body string
				switch req.URL.String() {
				case page:
					body = `<head><meta content="` + tc.imageURL + `" property="og:image"></head>`
				case artwork:
					body = "official playlist artwork"
				default:
					status = http.StatusNotFound
				}

				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			client := Client{DownloadsDirFs: dir, dl: downloader.New(dir, config.Downloader{}, nil, dataCache, transport)}
			link := types.Link{Kind: types.LinkKindPlaylist, ID: "123"}
			meta, cover, err := client.DownloadHeader(t.Context(), link)
			require.Equal(t, playlistTitle, meta.Title)
			if tc.imageURL == artwork {
				require.NoError(t, err)
				require.Equal(t, "official playlist artwork", string(cover))
				_, cached, err := client.DownloadHeader(t.Context(), link)
				require.NoError(t, err)
				require.Equal(t, cover, cached)
			} else {
				require.Error(t, err)
				require.Empty(t, cover)
			}
			assert.Equal(t, tc.wantRequests, requests)
		})
	}
}
