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
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/mathutil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
)

type VNDTrackStream struct {
	URL                      string
	DownloadTimeout          time.Duration
	GetTrackFileSizeTimeout  time.Duration
	VNDTrackPartsConcurrency int
}

func (v *VNDTrackStream) saveTo(
	ctx context.Context,
	_ zerolog.Logger,
	transport http.RoundTripper,
	accessToken string,
	fileName string,
) (err error) {
	fileSize, err := v.fileSize(
		ctx,
		transport,
		accessToken,
	)
	if nil != err {
		return fmt.Errorf("unexpected error while getting track file size: %w", err)
	}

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

	wg, wgctx := errgroup.WithContext(ctx)
	wg.SetLimit(max(1, v.VNDTrackPartsConcurrency))

	numChunks := mathutil.DivCeil(fileSize, singlePartChunkSize)
	for i := range numChunks {
		if nil != wgctx.Err() {
			break
		}

		wg.Go(func() (err error) {
			if err := wgctx.Err(); nil != err {
				return fmt.Errorf("start download worker: %w", err)
			}

			start := i * singlePartChunkSize
			end := start + min(singlePartChunkSize, fileSize-start) - 1

			chunkFileName := chunkPrefix + ".chunk." + strconv.Itoa(i)
			f, err := os.OpenFile(chunkFileName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o0600)
			if nil != err {
				return fmt.Errorf("create track part file: %w", err)
			}
			defer func() {
				if closeErr := f.Close(); nil != closeErr {
					err = errors.Join(err, fmt.Errorf("close track chunk file: %w", closeErr))
				}
			}()

			if err := v.downloadChunkRange(
				wgctx,
				transport,
				accessToken,
				start,
				end,
				f,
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
			return fmt.Errorf("write track chunk %d to file: %w", i, err)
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

func (v *VNDTrackStream) fileSize(
	ctx context.Context,
	transport http.RoundTripper,
	accessToken string,
) (size int, err error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodHead,
		v.URL,
		nil,
	)
	if nil != err {
		return 0, fmt.Errorf("create get track metada request: %w", err)
	}

	if err := authorizeMediaRequest(req, accessToken); nil != err {
		return 0, fmt.Errorf("validate media destination: %w", err)
	}

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       v.GetTrackFileSizeTimeout,
	}
	resp, err := client.Do(req)
	if nil != err {
		return 0, fmt.Errorf("send get track file size request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get track metadata response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
		contentLengthHdr := resp.Header.Get("Content-Length")
		size, err := strconv.Atoi(contentLengthHdr)
		if nil != err {
			return 0, fmt.Errorf("parse track content length: %w", err)
		}

		if size <= 0 || size > maxTrackBytes {
			return 0, fmt.Errorf("track content length outside supported range: %d", size)
		}

		return size, nil
	case http.StatusUnauthorized:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return 0, fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			return 0, fmt.Errorf("check if 401 response is token expired: %w", expiredErr)
		}

		if expired {
			return 0, auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			return 0, fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return 0, auth.ErrUnauthorized
		}

		return 0, errors.New("unexpected 401 response")
	case http.StatusTooManyRequests:
		return 0, ErrTooManyRequests
	case http.StatusForbidden:
		respBody, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return 0, fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBody)
		if nil != rateLimitedErr {
			return 0, fmt.Errorf("check if 403 response is too many requests: %w", rateLimitedErr)
		}

		if rateLimited {
			return 0, ErrTooManyRequests
		}

		return 0, errors.New("unexpected 403 response")
	default:
		return 0, fmt.Errorf("unexpected response code %d", code)
	}
}

type VNDManifest struct {
	MIMEType       string   `json:"mimeType"`
	Codec          string   `json:"codecs"`
	KeyID          *string  `json:"keyId"`
	EncryptionType string   `json:"encryptionType"`
	URLs           []string `json:"urls"`
}

func (v *VNDTrackStream) downloadChunkRange(
	ctx context.Context,
	transport http.RoundTripper,
	accessToken string,
	start, end int,
	f *os.File,
) (err error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		v.URL,
		nil,
	)
	if nil != err {
		return fmt.Errorf("create get track chunk request: %w", err)
	}

	if err := authorizeMediaRequest(req, accessToken); nil != err {
		return fmt.Errorf("validate media destination: %w", err)
	}
	req.Header.Add("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       v.DownloadTimeout,
	}
	resp, err := client.Do(req)
	if nil != err {
		return fmt.Errorf("send track chunk download request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get track chunk response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusPartialContent:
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
		respBody, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBody)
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

	want := int64(end-start) + 1
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, want+1))
	if nil != copyErr {
		return fmt.Errorf("write track chunk response body to file: %w", copyErr)
	}

	if n != want {
		return fmt.Errorf("track chunk size: got %d bytes, want %d", n, want)
	}

	return nil
}
