package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/mathutil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/mpd"
)

const (
	dashChunkConcurrency = 4
	maxTrackBytes        = 1 << 30
)

type dashStream struct {
	Info            mpd.StreamInfo
	DownloadTimeout time.Duration
}

func (d *dashStream) saveTo(
	ctx context.Context,
	_ zerolog.Logger,
	transport http.RoundTripper,
	accessToken string,
	fileName string,
) (err error) {
	chunks, err := os.MkdirTemp(filepath.Dir(fileName), ".tidal-chunks-*")
	if nil != err {
		return fmt.Errorf("create track chunk directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(chunks); nil != removeErr {
			err = errors.Join(err, fmt.Errorf("remove track chunk directory: %w", removeErr))
		}
	}()
	chunkPrefix := filepath.Join(chunks, "track")

	numChunks := mathutil.DivCeil(d.Info.Parts.Count, maxChunkParts)
	wg, wgctx := errgroup.WithContext(ctx)
	wg.SetLimit(dashChunkConcurrency)
	var trackBytes atomic.Int64
	for i := range numChunks {
		if nil != wgctx.Err() {
			break
		}

		wg.Go(func() error {
			if err := wgctx.Err(); nil != err {
				return fmt.Errorf("start download worker: %w", err)
			}

			if err := d.downloadChunk(
				wgctx,
				transport,
				accessToken,
				chunkPrefix,
				i,
				&trackBytes,
			); nil != err {
				return fmt.Errorf("download track chunk %d: %w", i, err)
			}

			return nil
		})
	}

	if err := wg.Wait(); nil != err {
		return fmt.Errorf("wait for track download workers: %w", err)
	}
	if err := ctx.Err(); nil != err {
		return fmt.Errorf("download canceled: %w", err)
	}

	// Sync the assembled track once after all writes succeed.
	f, err := os.OpenFile(fileName, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o0600)
	if nil != err {
		return fmt.Errorf("create track file: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close track file: %w", closeErr))
		}
		if nil != err {
			if removeErr := os.Remove(fileName); nil != removeErr {
				if !errors.Is(removeErr, os.ErrNotExist) {
					err = errors.Join(err, fmt.Errorf("remove incomplete track file: %w", removeErr))
				}
			}
		}
	}()

	for i := range numChunks {
		if err := ctx.Err(); nil != err {
			return fmt.Errorf("assemble track: %w", err)
		}
		chunkFileName := chunkPrefix + ".chunk." + strconv.Itoa(i)
		if err := writeChunkToTrackFile(ctx, f, chunkFileName); nil != err {
			return fmt.Errorf("write track chunk to file: %w", err)
		}
	}

	if err := ctx.Err(); nil != err {
		return fmt.Errorf("finish assembling track: %w", err)
	}

	if err := f.Sync(); nil != err {
		return fmt.Errorf("sync track file: %w", err)
	}

	return nil
}

func writeChunkToTrackFile(ctx context.Context, f *os.File, chunkFileName string) (err error) {
	fp, err := os.OpenFile(chunkFileName, os.O_RDONLY, 0o0600)
	if nil != err {
		return fmt.Errorf("open track chunk file: %w", err)
	}
	defer func() {
		if closeErr := fp.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close track chunk file: %w", closeErr))
		}
	}()

	const copyBlockSize = 1 << 20
	for {
		if err := ctx.Err(); nil != err {
			return fmt.Errorf("copy track chunk: %w", err)
		}
		_, err := io.CopyN(f, fp, copyBlockSize)
		if errors.Is(err, io.EOF) {
			break
		}
		if nil != err {
			return fmt.Errorf("copy track chunk to track file: %w", err)
		}
	}

	if err := os.Remove(chunkFileName); nil != err {
		return fmt.Errorf("remove track chunk file: %w", err)
	}

	return nil
}

func (d *dashStream) downloadChunk(
	ctx context.Context,
	transport http.RoundTripper,
	accessToken string,
	fileName string,
	idx int,
	trackBytes *atomic.Int64,
) (err error) {
	f, err := os.OpenFile(
		fileName+".chunk."+strconv.Itoa(idx),
		os.O_CREATE|os.O_WRONLY|os.O_TRUNC,
		0o600,
	)
	if nil != err {
		return fmt.Errorf("create track chunk file: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close track chunk file: %w", closeErr))
		}
	}()

	start := idx * maxChunkParts
	end := start + min(maxChunkParts, d.Info.Parts.Count-start)

	// Reuse one buffer for the HTTP bodies in this chunk. Hide File.ReadFrom
	// so CopyBuffer uses the supplied buffer for bodies that only implement Read.
	buffer := make([]byte, 32<<10)
	dst := struct{ io.Writer }{f}

	for i := start; i < end; i++ {
		link := strings.Replace(
			d.Info.Parts.InitializationURLTemplate,
			"$Number$",
			strconv.Itoa(i),
			1,
		)
		if err := d.downloadSegment(
			ctx,
			transport,
			accessToken,
			link,
			dst,
			buffer,
		); nil != err {
			return fmt.Errorf("download track segment: %w", err)
		}
	}

	info, err := f.Stat()
	if nil != err {
		return fmt.Errorf("stat track chunk: %w", err)
	}
	if trackBytes.Add(info.Size()) > maxTrackBytes {
		return errors.New("track exceeds size limit")
	}

	return nil
}

func (d *dashStream) downloadSegment(
	ctx context.Context,
	transport http.RoundTripper,
	accessToken string,
	link string,
	dst io.Writer,
	buffer []byte,
) (err error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		link,
		nil,
	)
	if nil != err {
		return fmt.Errorf("create get track segment request: %w", err)
	}

	if err := authorizeMediaRequest(req, accessToken); nil != err {
		return fmt.Errorf("validate media destination: %w", err)
	}

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       d.DownloadTimeout,
	}
	resp, err := client.Do(req)
	if nil != err {
		return fmt.Errorf("send track segment download request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get track segment response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			return fmt.Errorf("check if 401 response is token expired: %w", expiredErr)
		}

		if expired {
			return auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			return fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return auth.ErrUnauthorized
		}

		return errors.New("unexpected 401 response")
	case http.StatusTooManyRequests:
		return ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			return fmt.Errorf("check if 403 response is too many requests: %w", rateLimitedErr)
		}

		if rateLimited {
			return ErrTooManyRequests
		}

		return errors.New("unexpected 403 response")
	default:
		return fmt.Errorf("unexpected response code %d", code)
	}

	const maxSegmentBytes = 16 << 20
	n, copyErr := io.CopyBuffer(dst, io.LimitReader(resp.Body, maxSegmentBytes+1), buffer)
	if nil != copyErr {
		return fmt.Errorf("write track segment to file: %w", copyErr)
	}

	if n > maxSegmentBytes {
		return errors.New("track segment exceeds size limit")
	}
	if n == 0 {
		return errors.New("empty track segment")
	}

	return nil
}
