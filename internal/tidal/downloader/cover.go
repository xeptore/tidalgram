package downloader

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

var errCoverNotFound = errors.New("TIDAL cover not found")

//go:embed placeholder-cover.jpg
var placeholderCoverBytes []byte

func (d *Downloader) fetchCover(
	ctx context.Context,
	coverID string,
) (b []byte, err error) {
	cachedCover, err := d.cache.Covers.Fetch(
		ctx,
		coverID,
		cache.DefaultDownloadedCoverTTL,
		func() ([]byte, error) {
			if coverID == "" {
				return placeholderCoverBytes, nil
			}

			image, err := d.downloadCover(ctx, coverID)
			if errors.Is(err, errCoverNotFound) {
				return placeholderCoverBytes, nil
			}

			return image, err
		},
	)
	if nil != err {
		return nil, fmt.Errorf("download cover: %w", err)
	}

	return cachedCover, nil
}

// PlaylistCover uses the playlist's square image, whose largest published size is 1080.
func (d *Downloader) PlaylistCover(ctx context.Context, coverID string) ([]byte, error) {
	return d.sizedCover(ctx, coverID, 1080)
}

func (d *Downloader) sizedCover(ctx context.Context, coverID string, size int) ([]byte, error) {
	key := fmt.Sprintf("%s:%d", coverID, size)
	data, err := d.cache.Covers.Fetch(ctx, key, cache.DefaultDownloadedCoverTTL, func() ([]byte, error) {
		return d.downloadCoverSize(ctx, coverID, size)
	})
	if err != nil {
		return nil, fmt.Errorf("fetch square cover: %w", err)
	}

	return data, nil
}

// MixCover downloads the largest published square image from the existing CDN.
func (d *Downloader) MixCover(ctx context.Context, address string) ([]byte, error) {
	if !validCoverURL(address) {
		return nil, errors.New("invalid TIDAL mix cover URL")
	}
	data, err := d.cache.Covers.Fetch(ctx, address, cache.DefaultDownloadedCoverTTL, func() ([]byte, error) {
		return d.downloadCoverURL(ctx, address)
	})
	if err != nil {
		return nil, fmt.Errorf("fetch mix cover: %w", err)
	}

	return data, nil
}

func validCoverURL(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Host == "resources.tidal.com" && u.User == nil
}

// IsPlaceholderCover reports whether the audio thumbnail is the built-in fallback.
func IsPlaceholderCover(data []byte) bool {
	return bytes.Equal(data, placeholderCoverBytes)
}

func (d *Downloader) downloadCover(
	ctx context.Context,
	coverID string,
) ([]byte, error) {
	return d.downloadCoverSize(ctx, coverID, 1280)
}

func (d *Downloader) downloadCoverSize(ctx context.Context, coverID string, size int) ([]byte, error) {
	if !types.ValidMediaID(coverID) {
		return nil, errors.New("invalid TIDAL cover ID")
	}

	coverURL, err := url.JoinPath(
		fmt.Sprintf(coverURLFormat, strings.ReplaceAll(coverID, "-", "/"), size, size),
	)
	if nil != err {
		return nil, fmt.Errorf("join cover base url with cover filepath: %w", err)
	}

	return d.downloadCoverURL(ctx, coverURL)
}

func (d *Downloader) downloadCoverURL(ctx context.Context, coverURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		coverURL,
		nil,
	)
	if nil != err {
		return nil, fmt.Errorf("create get cover request: %w", err)
	}

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.DownloadCover) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send download cover request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get track cover response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return nil, errCoverNotFound
	case http.StatusUnauthorized:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return nil, fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			return nil, fmt.Errorf("check if 401 response is token expired: %w", expiredErr)
		}

		if expired {
			return nil, auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			return nil, fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return nil, auth.ErrUnauthorized
		}

		return nil, errors.New("unexpected 401 response")
	case http.StatusTooManyRequests:
		return nil, ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return nil, fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			return nil, fmt.Errorf("check if 403 response is too many requests: %w", rateLimitedErr)
		}

		if rateLimited {
			return nil, ErrTooManyRequests
		}

		return nil, errors.New("unexpected 403 response")
	default:
		return nil, fmt.Errorf("unexpected status code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	return respBytes, nil
}
