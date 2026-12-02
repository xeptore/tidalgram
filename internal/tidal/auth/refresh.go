package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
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
		return nil, fmt.Errorf("join base url and token path: %w", err)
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
		return nil, fmt.Errorf("issue refresh token request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close response body: %w", closeErr))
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
			return nil, ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			return nil, fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return nil, ErrUnauthorized
		}

		return nil, errors.New("received unknown 401 response")
	case http.StatusBadRequest:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return nil, fmt.Errorf("read 400 response body: %w", err)
		}

		var respBody struct {
			Status           int    `json:"status"`
			Error            string `json:"error"`
			SubStatus        int    `json:"sub_status"`
			ErrorDescription string `json:"error_description"`
		}
		if err := json.Unmarshal(respBytes, &respBody); nil != err {
			return nil, fmt.Errorf("decode 400 response body: %w", err)
		}

		isInvalidGrant := respBody.Status == http.StatusBadRequest &&
			respBody.SubStatus == 11101 && respBody.Error == "invalid_grant"
		if isInvalidGrant && respBody.ErrorDescription == "Token could not be verified" {
			return nil, ErrUnauthorized
		}

		logger.
			Error().
			Int("status", respBody.Status).
			Int("sub_status", respBody.SubStatus).
			Msg("Unexpected 400 response")

		return nil, errors.New("received unknown 400 response")
	default:
		return nil, fmt.Errorf("unexpected status code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	expiresAt, err := extractExpiresAt(respBody.AccessToken)
	if nil != err {
		return nil, fmt.Errorf("extract expires at from 200 response body access token: %w", err)
	}

	if respBody.RefreshToken != "" {
		refreshToken = respBody.RefreshToken
	}

	return &Credentials{
		Token:        respBody.AccessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    expiresAt,
		CountryCode:  existingCreds.CountryCode,
	}, nil
}
