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
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/mathutil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/mpd"
)

const dashChunkConcurrency = 4

type dashStream struct {
	Info            mpd.StreamInfo
	DownloadTimeout time.Duration
}

func (d *dashStream) saveTo(
	ctx context.Context,
	logger zerolog.Logger,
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
	for i := range numChunks {
		if nil != wgctx.Err() {
			break
		}

		wg.Go(func() error {
			if err := wgctx.Err(); nil != err {
				return fmt.Errorf("start download worker: %w", err)
			}

			logger := logger.With().Int("chunk_index", i).Logger()

			if err := d.downloadChunk(
				wgctx,
				logger,
				transport,
				accessToken,
				chunkPrefix,
				i,
			); nil != err {
				return fmt.Errorf("download track chunk: %w", err)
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
		logger.Error().Err(err).Msg("Failed to create track file")
		return fmt.Errorf("create track file: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close track file")
			err = errors.Join(err, fmt.Errorf("close track file: %v", closeErr))
		}
		if nil != err {
			if removeErr := os.Remove(fileName); nil != removeErr {
				if !errors.Is(removeErr, os.ErrNotExist) {
					logger.Error().Err(removeErr).Msg("Failed to remove incomplete track file")
					err = errors.Join(err, fmt.Errorf("remove incomplete track file: %v", removeErr))
				}
			}
		}
	}()

	for i := range numChunks {
		if err := ctx.Err(); nil != err {
			return fmt.Errorf("assemble track: %w", err)
		}
		chunkFileName := chunkPrefix + ".chunk." + strconv.Itoa(i)
		if err := writeChunkToTrackFile(ctx, f, logger, chunkFileName); nil != err {
			return fmt.Errorf("write track chunk to file: %w", err)
		}
	}

	if err := ctx.Err(); nil != err {
		return fmt.Errorf("finish assembling track: %w", err)
	}

	if err := f.Sync(); nil != err {
		logger.Error().Err(err).Msg("Failed to sync track file")
		return fmt.Errorf("sync track file: %v", err)
	}

	return nil
}

func writeChunkToTrackFile(ctx context.Context, f *os.File, logger zerolog.Logger, chunkFileName string) (err error) {
	fp, err := os.OpenFile(chunkFileName, os.O_RDONLY, 0o0600)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to open track chunk file")
		return fmt.Errorf("open track chunk file: %v", err)
	}
	defer func() {
		if closeErr := fp.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close track chunk file")
			err = errors.Join(err, fmt.Errorf("close track chunk file: %v", closeErr))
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
			logger.Error().Err(err).Msg("Failed to copy track chunk to track file")
			return fmt.Errorf("copy track chunk to track file: %w", err)
		}
	}

	if err := os.Remove(chunkFileName); nil != err {
		logger.Error().Err(err).Msg("Failed to remove track chunk file")
		return fmt.Errorf("remove track chunk file: %v", err)
	}

	return nil
}

func (d *dashStream) downloadChunk(
	ctx context.Context,
	logger zerolog.Logger,
	transport http.RoundTripper,
	accessToken string,
	fileName string,
	idx int,
) (err error) {
	f, err := os.OpenFile(
		fileName+".chunk."+strconv.Itoa(idx),
		os.O_CREATE|os.O_WRONLY|os.O_TRUNC,
		0o600,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create track chunk file")
		return fmt.Errorf("create track chunk file: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close track chunk file")
			err = errors.Join(err, fmt.Errorf("close track chunk file: %v", closeErr))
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
			logger,
			transport,
			accessToken,
			link,
			dst,
			buffer,
		); nil != err {
			return fmt.Errorf("download track segment: %w", err)
		}
	}

	return nil
}

func (d *dashStream) downloadSegment(
	ctx context.Context,
	logger zerolog.Logger,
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
		logger.Error().Err(err).Msg("Failed to create get track segment request")
		return fmt.Errorf("create get track segment request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{Transport: transport, Timeout: d.DownloadTimeout} //nolint:exhaustruct_v5
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send track segment download request")
		return fmt.Errorf("send track segment download request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get track segment response body")
			err = errors.Join(err, fmt.Errorf("close get track segment response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 401 response body")
			return fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			logger.Error().
				Err(expiredErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token expired")

			return fmt.Errorf("check if 401 response is token expired: %v", expiredErr)
		}

		if expired {
			return auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			logger.Error().
				Err(invalidErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token invalid")

			return fmt.Errorf("check if 401 response is token invalid: %v", invalidErr)
		}

		if invalid {
			return auth.ErrUnauthorized
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 401 response")

		return fmt.Errorf("unexpected 401 response with body: %s", string(respBytes))
	case http.StatusTooManyRequests:
		return ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 403 response body")
			return fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			logger.Error().
				Err(rateLimitedErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 403 response is too many requests")

			return fmt.Errorf("check if 403 response is too many requests: %v", rateLimitedErr)
		}

		if rateLimited {
			return ErrTooManyRequests
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 403 response")

		return fmt.Errorf("unexpected 403 response with body: %s", string(respBytes))
	default:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", code).Msg("Failed to read response body")
			return fmt.Errorf("read response body: %w", err)
		}

		logger.Error().Int("status_code", code).Bytes("response_body", respBytes).Msg("Unexpected response status code")

		return fmt.Errorf("unexpected response code %d with body: %s", code, string(respBytes))
	}

	n, copyErr := io.CopyBuffer(dst, resp.Body, buffer)
	if nil != copyErr {
		logger.Error().Err(copyErr).Msg("Failed to write track segment to file")
		return fmt.Errorf("write track segment to file: %w", copyErr)
	}

	if n == 0 {
		return errors.New("empty track segment")
	}

	return nil
}
