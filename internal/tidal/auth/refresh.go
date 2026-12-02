package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/httputil"
)

func (a *Auth) RefreshToken(ctx context.Context, logger zerolog.Logger) error {
	previous := a.credentials.Load()
	if err := a.updates.Acquire(ctx, 1); nil != err {
		return fmt.Errorf("wait to refresh token: %w", err)
	}
	defer a.updates.Release(1)

	if a.credentials.Load() != previous {
		return nil
	}

	newCreds, err := a.refreshToken(ctx, logger)
	if nil != err {
		return fmt.Errorf("refresh token: %w", err)
	}

	return a.saveCredentials(newCreds)
}

func (a *Auth) refreshToken(ctx context.Context, logger zerolog.Logger) (creds *Credentials, err error) {
	reqURL, err := url.JoinPath(baseURL, "/token")
	if nil != err {
		logger.Error().Err(err).Msg("Failed to join base URL and token path")
		return nil, fmt.Errorf("join base url and token path: %v", err)
	}

	existingCreds := a.credentials.Load()

	reqParams := make(url.Values, 4)
	reqParams.Add("client_id", clientID)
	refreshToken := existingCreds.RefreshToken
	reqParams.Add("refresh_token", refreshToken)
	reqParams.Add("grant_type", "refresh_token")
	reqParams.Add("scope", "r_usr+w_usr+w_sub")
	reqParamsStr := reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		reqURL,
		bytes.NewBufferString(reqParamsStr),
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create refresh token request")
		return nil, fmt.Errorf("create refresh token request: %w", err)
	}

	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Add("Accept", "application/json")
	req.Header.Add(
		"Authorization",
		"Basic "+base64.StdEncoding.Strict().EncodeToString([]byte(clientID+":"+clientSecret)),
	)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     a.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       5 * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to issue refresh token request")
		return nil, fmt.Errorf("issue refresh token request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close response body")
			err = errors.Join(err, fmt.Errorf("close response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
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
			return nil, ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			logger.Error().
				Err(invalidErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token invalid")

			return nil, fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return nil, ErrUnauthorized
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 401 response")

		return nil, fmt.Errorf("received unknown 401 response with body: %s", string(respBytes))
	case http.StatusBadRequest:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 400 response body")
			return nil, fmt.Errorf("read 400 response body: %w", err)
		}

		var respBody struct {
			Status           int    `json:"status"`
			Error            string `json:"error"`
			SubStatus        int    `json:"sub_status"`
			ErrorDescription string `json:"error_description"`
		}
		if err := json.Unmarshal(respBytes, &respBody); nil != err {
			logger.Error().Err(err).Msg("Failed to decode 400 response body")
			return nil, fmt.Errorf("decode 400 response body: %v", err)
		}

		isInvalidGrant := respBody.Status == http.StatusBadRequest &&
			respBody.SubStatus == 11101 && respBody.Error == "invalid_grant"
		if isInvalidGrant && respBody.ErrorDescription == "Token could not be verified" {
			return nil, ErrUnauthorized
		}

		logger.
			Error().
			Int("status", respBody.Status).
			Str("error", respBody.Error).
			Int("sub_status", respBody.SubStatus).
			Str("error_description", respBody.ErrorDescription).
			Bytes("response_body", respBytes).
			Msg("Unexpected 400 response")

		return nil, fmt.Errorf("received unknown 400 response with body: %s", string(respBytes))
	default:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", code).Msg("Failed to read response body")
			return nil, fmt.Errorf("read response body: %w", err)
		}

		logger.Error().Int("status_code", code).Bytes("response_body", respBytes).Msg("Unexpected response status code")

		return nil, fmt.Errorf("unexpected status code %d with body: %s", code, string(respBytes))
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read 200 response body")
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 200 response body")
		return nil, fmt.Errorf("decode 200 response body: %v", err)
	}

	expiresAt, err := extractExpiresAt(respBody.AccessToken)
	if nil != err {
		return nil, fmt.Errorf("extract expires at from 200 response body access token: %v", err)
	}

	return &Credentials{
		Token:        respBody.AccessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    expiresAt,
		CountryCode:  existingCreds.CountryCode,
	}, nil
}
