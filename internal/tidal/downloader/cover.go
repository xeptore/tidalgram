package downloader

import (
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

			return d.downloadCover(
				ctx,
				coverID,
			)
		},
	)
	if nil != err {
		return nil, fmt.Errorf("download cover: %w", err)
	}

	return cachedCover, nil
}

func (d *Downloader) downloadCover(
	ctx context.Context,
	coverID string,
) ([]byte, error) {
	if !types.ValidMediaID(coverID) {
		return nil, errors.New("invalid TIDAL cover ID")
	}

	coverURL, err := url.JoinPath(
		fmt.Sprintf(coverURLFormat, strings.ReplaceAll(coverID, "-", "/")),
	)
	if nil != err {
		return nil, fmt.Errorf("join cover base url with cover filepath: %w", err)
	}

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
