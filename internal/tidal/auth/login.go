package auth

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/httputil"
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
	pollInterval := time.Duration(res.Interval) * pollUnit
	ticker := time.NewTicker(pollInterval)
	logger.Trace().Dur("expires_in", expiresIn).Dur("poll_interval", pollInterval).Msg("TIDAL device authorization issued")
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
				started := time.Now()
				logger.Trace().Msg("Polling TIDAL for device authorization")
				creds, err := a.poll(ctx, logger, res)
				if nil != ctx.Err() {
					done <- loginContextError(ctx)
					return
				}
				if nil != err {
					if errors.Is(err, ErrUnauthorized) || errors.Is(err, context.DeadlineExceeded) {
						logger.Trace().
							Bool("timed_out", errors.Is(err, context.DeadlineExceeded)).
							Dur("elapsed", time.Since(started)).
							Msg("TIDAL device authorization poll will retry")

						continue
					}

					done <- fmt.Errorf("authorization request poll: %w", err)

					return
				}

				logger.Trace().Dur("elapsed", time.Since(started)).Msg("Saving TIDAL login credentials")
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
	const reqURL = baseURL + "/device_authorization"

	reqParams := make(url.Values, 2)
	reqParams.Add("client_id", clientID)
	reqParams.Add("scope", "r_usr+w_usr+w_sub")
	reqParamsStr := reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		reqURL,
		strings.NewReader(reqParamsStr),
	)
	if nil != err {
		return nil, fmt.Errorf("create device authorization request %s: %w", reqURL, err)
	}

	req.Header.Add("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     a.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       5 * time.Second,
	}
	logger.Trace().Dur("timeout", client.Timeout).Msg("Sending TIDAL device authorization request")
	started := time.Now()
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("issue device authorization request: %w", err)
	}
	logger.Trace().
		Int("status_code", resp.StatusCode).
		Dur("elapsed", time.Since(started)).
		Msg("Received TIDAL device authorization response headers")
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close response body: %w", closeErr))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		logger.
			Error().
			Int("status_code", resp.StatusCode).
			Msg("Unexpected status code from device authorization request")

		return nil, fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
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
		return nil, fmt.Errorf("join token url: %w", err)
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
		strings.NewReader(reqParamsStr),
	)
	if nil != err {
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
	logger.Trace().Dur("timeout", client.Timeout).Msg("Sending TIDAL token request")
	started := time.Now()
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("issue token request: %w", err)
	}
	logger.Trace().
		Int("status_code", resp.StatusCode).
		Dur("elapsed", time.Since(started)).
		Msg("Received TIDAL token response headers")
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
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

		if respBody.Status == 400 &&
			respBody.Error == "authorization_pending" &&
			respBody.SubStatus == 1002 &&
			respBody.ErrorDescription == "Device Authorization code is not authorized yet" {
			return nil, ErrUnauthorized
		}

		logger.
			Error().
			Int("status", respBody.Status).
			Int("sub_status", respBody.SubStatus).
			Msg("Unexpected 400 response")

		return nil, errors.New("unexpected 400 response")
	default:
		return nil, fmt.Errorf("unexpected status code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read response body: %w", err)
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
		return nil, fmt.Errorf("create me request %s: %w", meURL, err)
	}

	req.Header.Add("Authorization", "Bearer "+token)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     a.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       5 * time.Second,
	}
	logger.Trace().Dur("timeout", client.Timeout).Msg("Sending TIDAL account profile request")
	started := time.Now()
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send me request: %w", err)
	}
	logger.Trace().
		Int("status_code", resp.StatusCode).
		Dur("elapsed", time.Since(started)).
		Msg("Received TIDAL account profile response headers")
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close me response body: %w", closeErr))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		logger.
			Error().
			Int("status_code", resp.StatusCode).
			Msg("Unexpected response status code")

		return nil, fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var respBody struct {
		CountryCode string `json:"countryCode"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	if len(respBody.CountryCode) == 0 {
		return nil, errors.New("country code is empty")
	}

	return &Me{CountryCode: respBody.CountryCode}, nil
}
