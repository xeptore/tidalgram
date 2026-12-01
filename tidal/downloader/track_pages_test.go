package downloader //nolint:testpackage // Exercises the internal pagination helper with a fake transport.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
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
		zerolog.Nop(),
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
