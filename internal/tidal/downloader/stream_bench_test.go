package downloader //nolint:testpackage // Benchmarks the internal stream writers.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/tidal/mpd"
)

func BenchmarkDASHSave(b *testing.B) {
	const segments = 31
	const segmentSize = 256 << 10
	var payloads [segments][]byte
	for i := range payloads {
		payloads[i] = bytes.Repeat([]byte{byte(i)}, segmentSize)
	}
	stream := dashStream{
		Info: mpd.StreamInfo{Parts: mpd.Parts{ //nolint:exhaustruct_v5
			InitializationURLTemplate: "https://audio.tidal.com/segment/$Number$",
			Count:                     segments,
		}},
		DownloadTimeout: time.Minute,
	}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		index, err := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/segment/"))
		if err != nil || index < 0 || index >= len(payloads) {
			return nil, fmt.Errorf("unexpected segment URL %q", req.URL.Path)
		}
		segment := payloads[index]

		// Expose Read only, like an HTTP response body.
		return &http.Response{ //nolint:exhaustruct_v5
			StatusCode:    http.StatusOK,
			Body:          io.NopCloser(struct{ io.Reader }{bytes.NewReader(segment)}),
			ContentLength: int64(len(segment)),
		}, nil
	})
	path := filepath.Join(b.TempDir(), "track")
	ctx := b.Context()
	logger := zerolog.Nop()
	b.SetBytes(segments * segmentSize)
	b.ReportAllocs()
	for b.Loop() {
		if err := stream.saveTo(ctx, logger, transport, "token", path); err != nil {
			b.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	if len(got) != segments*segmentSize {
		b.Fatalf("track size = %d, want %d", len(got), segments*segmentSize)
	}
	for i, want := range payloads {
		if !bytes.Equal(got[i*segmentSize:(i+1)*segmentSize], want) {
			b.Fatalf("track segment %d has unexpected contents", i)
		}
	}
}

func BenchmarkVNDSave(b *testing.B) {
	const chunks = 8
	const fileSize = chunks * singlePartChunkSize
	chunk := bytes.Repeat([]byte{0xac}, singlePartChunkSize)
	stream := VNDTrackStream{
		URL:                      "https://audio.tidal.com/track",
		DownloadTimeout:          time.Minute,
		GetTrackFileSizeTimeout:  time.Minute,
		VNDTrackPartsConcurrency: 4,
	}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodHead {
			return &http.Response{ //nolint:exhaustruct_v5
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Length": {strconv.Itoa(fileSize)}},
				Body:       http.NoBody,
			}, nil
		}

		return &http.Response{ //nolint:exhaustruct_v5
			StatusCode:    http.StatusPartialContent,
			Body:          io.NopCloser(struct{ io.Reader }{bytes.NewReader(chunk)}),
			ContentLength: int64(len(chunk)),
		}, nil
	})
	path := filepath.Join(b.TempDir(), "track")
	ctx := b.Context()
	logger := zerolog.Nop()
	b.SetBytes(fileSize)
	b.ReportAllocs()
	for b.Loop() {
		if err := stream.saveTo(ctx, logger, transport, "token", path); err != nil {
			b.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	if info.Size() != fileSize {
		b.Fatalf("track size = %d, want %d", info.Size(), fileSize)
	}
}
