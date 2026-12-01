package downloader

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
	var offsets []string
	d := Downloader{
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
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	volumes, err := d.getAlbumVolumes(t.Context(), zerolog.Nop(), "token", "DE", "123", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(volumes) != 3 || len(volumes[0]) != 0 || len(volumes[1]) != 1 || volumes[1][0].ID != "42" || len(volumes[2]) != 0 {
		t.Fatalf("unexpected volume order or contents: %+v", volumes)
	}
	if strings.Join(offsets, ",") != "0,1" {
		t.Fatalf("unexpected offsets: %v", offsets)
	}
}
