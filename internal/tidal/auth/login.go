package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/must"
)

type LoginLink struct {
	URL       string
	ExpiresIn time.Duration
}

func (a *Auth) InitiateLoginFlow(ctx context.Context, logger zerolog.Logger) (*LoginLink, <-chan error, error) {
	res, err := a.issueAuthorizationRequest(ctx, logger)
	if nil != err {
		return nil, nil, fmt.Errorf("issue authorization request: %w", err)
	}

	const pollUnit = 5 * time.Second
	if res.ExpiresIn <= 0 || int64(res.ExpiresIn) > math.MaxInt64/int64(time.Second) {
		return nil, nil, fmt.Errorf("invalid device authorization expiry: %d seconds", res.ExpiresIn)
	}
	if res.Interval <= 0 || int64(res.Interval) > math.MaxInt64/int64(pollUnit) {
		return nil, nil, fmt.Errorf("invalid device authorization interval: %d seconds", res.Interval)
	}

	expiresIn := time.Duration(res.ExpiresIn) * time.Second
	ctx, cancel := context.WithTimeoutCause(ctx, expiresIn, ErrLoginLinkExpired)
	ticker := time.NewTicker(time.Duration(res.Interval) * pollUnit)
	// There is one terminal result, even if the caller stops receiving.
	done := make(chan error, 1)

	go func() {
		defer close(done)
		defer ticker.Stop()
		defer cancel()

		for {
			select {
			case <-ctx.Done():
				done <- loginContextError(ctx)
				return
			case <-ticker.C:
				creds, err := a.poll(ctx, logger, res)
				if nil != ctx.Err() {
					done <- loginContextError(ctx)
					return
				}
				if nil != err {
					if errors.Is(err, ErrUnauthorized) || errors.Is(err, context.DeadlineExceeded) {
						continue
					}

					done <- fmt.Errorf("authorization request poll: %w", err)

					return
				}

				err = a.saveLoginCredentials(ctx, creds)
				if nil != err && nil != ctx.Err() {
					err = loginContextError(ctx)
				}
				done <- err

				return
			}
		}
	}()

	return &LoginLink{
		URL:       res.URL,
		ExpiresIn: expiresIn,
	}, done, nil
}

func loginContextError(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), ErrLoginLinkExpired) {
		return ErrLoginLinkExpired
	}

	return ctx.Err() //nolint:wrapcheck // Preserve the caller's cancellation or deadline.
}

type authorizationResponse struct {
	URL        string
	DeviceCode string
	ExpiresIn  int
	Interval   int
}

func (a *Auth) issueAuthorizationRequest(
	ctx context.Context,
	logger zerolog.Logger,
) (out *authorizationResponse, err error) {
	reqURL, err := url.JoinPath(baseURL, "/device_authorization")
	must.Be(nil == err, "device authorization URL must be a valid URL")

	reqParams := make(url.Values, 2)
	reqParams.Add("client_id", clientID)
	reqParams.Add("scope", "r_usr+w_usr+w_sub")
	reqParamsStr := reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		reqURL,
		bytes.NewBufferString(reqParamsStr),
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create device authorization request")
		return nil, fmt.Errorf("create device authorization request %s: %w", reqURL, err)
	}

	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     a.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       5 * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to issue device authorization request")
		return nil, fmt.Errorf("issue device authorization request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close response body: %v", closeErr))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", resp.StatusCode).Msg("Failed to read response body")
			return nil, fmt.Errorf("read response body: %w", err)
		}

		logger.
			Error().
			Int("status_code", resp.StatusCode).
			Bytes("response_body", respBytes).
			Msg("Unexpected status code from device authorization request")

		return nil, fmt.Errorf("unexpected status code %d with body: %s", resp.StatusCode, string(respBytes))
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		logger.Error().Err(err).Int("status_code", resp.StatusCode).Msg("Failed to read response body")
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var respBody struct {
		DeviceCode      string `json:"deviceCode"`
		UserCode        string `json:"userCode"`
		VerificationURI string `json:"verificationUri"`
		ExpiresIn       int    `json:"expiresIn"`
		Interval        int    `json:"interval"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 200 response body")
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	if respBody.VerificationURI != "link.tidal.com" || respBody.UserCode == "" {
		return nil, errors.New("invalid device verification link")
	}

	//nolint:exhaustruct_v5
	authorizationURL := url.URL{
		Scheme: "https",
		Host:   respBody.VerificationURI,
		Path:   respBody.UserCode,
	}
	authorizationURLStr := authorizationURL.String()

	return &authorizationResponse{
		URL:        authorizationURLStr,
		DeviceCode: respBody.DeviceCode,
		ExpiresIn:  respBody.ExpiresIn,
		Interval:   respBody.Interval,
	}, nil
}

func (a *Auth) poll(ctx context.Context, logger zerolog.Logger, r *authorizationResponse) (*Credentials, error) {
	reqURL, err := url.JoinPath(baseURL, "/token")
	if nil != err {
		logger.Error().Err(err).Msg("Failed to join token URL")
		return nil, fmt.Errorf("join token url: %v", err)
	}

	reqParams := make(url.Values, 4)
	reqParams.Add("client_id", clientID)
	reqParams.Add("scope", "r_usr+w_usr+w_sub")
	reqParams.Add("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	reqParams.Add("device_code", r.DeviceCode)
	reqParamsStr := reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		reqURL,
		bytes.NewBufferString(reqParamsStr),
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create token request")
		return nil, fmt.Errorf("create token request %s: %w", reqURL, err)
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
		Timeout:       10 * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to issue token request")
		return nil, fmt.Errorf("issue token request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close response body")
			err = errors.Join(err, fmt.Errorf("close response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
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
			logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 400 response body")
			return nil, fmt.Errorf("decode 400 response body: %w", err)
		}

		if respBody.Status == 400 &&
			respBody.Error == "authorization_pending" &&
			respBody.SubStatus == 1002 &&
			respBody.ErrorDescription == "Device Authorization code is not authorized yet" {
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

		return nil, fmt.Errorf("unexpected 400 response with body: %s", string(respBytes))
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
		logger.Error().Err(err).Msg("Failed to read response body")
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var respBody struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 200 response body")
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	expiresAt, err := extractExpiresAt(respBody.AccessToken)
	if nil != err {
		return nil, fmt.Errorf("extract expires at from access token: %w", err)
	}

	me, err := a.fetchMe(ctx, logger, respBody.AccessToken)
	if nil != err {
		return nil, fmt.Errorf("get me: %w", err)
	}

	return &Credentials{
		Token:        respBody.AccessToken,
		RefreshToken: respBody.RefreshToken,
		ExpiresAt:    expiresAt,
		CountryCode:  me.CountryCode,
	}, nil
}

type Me struct {
	CountryCode string
}

func (a *Auth) fetchMe(ctx context.Context, logger zerolog.Logger, token string) (*Me, error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		meURL,
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create me request")
		return nil, fmt.Errorf("create me request %s: %w", meURL, err)
	}

	req.Header.Add("Authorization", "Bearer "+token)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     a.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       5 * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send me request")
		return nil, fmt.Errorf("send me request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close me response body")
			err = errors.Join(err, fmt.Errorf("close me response body: %v", closeErr))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", resp.StatusCode).Msg("Failed to read response body")
			return nil, fmt.Errorf("read response body: %w", err)
		}

		logger.
			Error().
			Int("status_code", resp.StatusCode).
			Bytes("response_body", respBytes).
			Msg("Unexpected response status code")

		return nil, fmt.Errorf("unexpected status code %d with body: %s", resp.StatusCode, string(respBytes))
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read response body")
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var respBody struct {
		CountryCode string `json:"countryCode"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 200 response body")
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	if len(respBody.CountryCode) == 0 {
		return nil, errors.New("country code is empty")
	}

	return &Me{CountryCode: respBody.CountryCode}, nil
}
