package downloader

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
)

//go:embed placeholder-cover.jpg
var placeholderCoverBytes []byte

func (d *Downloader) fetchCover(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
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
				logger,
				accessToken,
				coverID,
			)
		},
	)
	if nil != err {
		return nil, fmt.Errorf("download cover: %w", err)
	}

	return cachedCover.Value(), nil
}

func (d *Downloader) downloadCover(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	coverID string,
) ([]byte, error) {
	coverURL, err := url.JoinPath(
		fmt.Sprintf(coverURLFormat, strings.ReplaceAll(coverID, "-", "/")),
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to join cover base URL with cover filepath")
		return nil, fmt.Errorf("join cover base url with cover filepath: %v", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		coverURL,
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get cover request")
		return nil, fmt.Errorf("create get cover request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport: d.transport,
		Timeout:   time.Duration(d.conf.Timeouts.DownloadCover) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send download cover request")
		return nil, fmt.Errorf("send download cover request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get track cover response body")
			err = errors.Join(err, fmt.Errorf("close get track cover response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 401 response body")
			return nil, fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			logger.Error().
				Err(expiredErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token expired")

			return nil, fmt.Errorf("check if 401 response is token expired: %v", expiredErr)
		}

		if expired {
			return nil, auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			logger.Error().
				Err(invalidErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token invalid")

			return nil, fmt.Errorf("check if 401 response is token invalid: %v", invalidErr)
		}

		if invalid {
			return nil, auth.ErrUnauthorized
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 401 response")

		return nil, fmt.Errorf("unexpected 401 response with body: %s", string(respBytes))
	case http.StatusTooManyRequests:
		return nil, ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 403 response body")
			return nil, fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			logger.Error().
				Err(rateLimitedErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 403 response is too many requests")

			return nil, fmt.Errorf("check if 403 response is too many requests: %v", rateLimitedErr)
		}

		if rateLimited {
			return nil, ErrTooManyRequests
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 403 response")

		return nil, fmt.Errorf("unexpected 403 response with body: %s", string(respBytes))
	default:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", code).Msg("Failed to read response body")
			return nil, fmt.Errorf("read response body: %w", err)
		}

		logger.Error().Int("status_code", code).Bytes("response_body", respBytes).Msg("Unexpected response status code")

		return nil, fmt.Errorf("unexpected status code %d with body: %s", code, string(respBytes))
	}

	respBytes, err := io.ReadAll(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read response body")
		return nil, fmt.Errorf("read response body: %w", err)
	}

	return respBytes, nil
}
