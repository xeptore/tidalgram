package downloader //nolint:testpackage // Exercises the internal pagination helper with a fake transport.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAlbumVolumesPreserveEmptyVolumesAcrossFilteredPages(t *testing.T) {
	t.Parallel()

	offsets := []string{}
	d := Downloader{ //nolint:exhaustruct_v5 // The pagination helper only uses the transport.
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			offset := req.URL.Query().Get("offset")
			offsets = append(offsets, offset)
			var body string
			switch offset {
			case "0":
				body = `{"totalNumberOfItems":2,"items":[{"type":"track","item":{"volumeNumber":1,"streamReady":false}}]}`
			case "1":
				body = `{"totalNumberOfItems":2,"items":[{"type":"track","item":{"id":42,"volumeNumber":2,"streamReady":true}}]}`
			default:
				return nil, fmt.Errorf("unexpected offset %s", offset)
			}

			return &http.Response{ //nolint:exhaustruct_v5 // Status and body are sufficient.
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	}
	volumes, err := d.fetchAlbumVolumes(
		t.Context(),
		"token",
		"DE",
		"123",
		3,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(volumes) != 3 {
		t.Fatalf("got %d volumes, want 3", len(volumes))
	}
	emptyOuterVolumes := len(volumes[0]) == 0 && len(volumes[2]) == 0
	hasExpectedTrack := len(volumes[1]) == 1 && volumes[1][0].ID == "42"
	if !emptyOuterVolumes || !hasExpectedTrack {
		t.Fatalf("unexpected volume order or contents: %+v", volumes)
	}
	if strings.Join(offsets, ",") != "0,1" {
		t.Fatalf("unexpected offsets: %v", offsets)
	}
}

func TestPlaylistTrackCuts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		cutField string
		rejected bool
	}{
		{name: "missing", cutField: "", rejected: false},
		{name: "null", cutField: `"any":null,`, rejected: false},
		{name: "false", cutField: `"any":false,`, rejected: true},
		{name: "object", cutField: `"any":{},`, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := `{"totalNumberOfItems":1,"items":[{"type":"track",` + tc.cutField +
				`"item":{"id":42,"streamReady":true}}]}`
			d := Downloader{ //nolint:exhaustruct_v5 // The pagination helper only uses the transport.
				transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{ //nolint:exhaustruct_v5 // Status and body are sufficient.
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				}),
			}
			visited := 0
			err := d.walkTrackPages(t.Context(), trackPageQuery{
				token: "token", country: "DE", itemsURL: "https://api.tidal.com/items",
				rejectCuts: true, shouldReadCredits: false,
			}, func(ListTrackMeta, TrackCreditsResponse) error {
				visited++
				return nil
			})
			if tc.rejected {
				if err == nil || err.Error() != "cut items are not supported" || visited != 0 {
					t.Fatalf("want cut rejected before visiting, got %d visits and error %v", visited, err)
				}
			} else if err != nil || visited != 1 {
				t.Fatalf("want one track, got %d visits and error %v", visited, err)
			}
		})
	}
}
