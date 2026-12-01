package auth

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/semaphore"

	"github.com/xeptore/tidalgram/internal/tidal/fs"
)

const (
	clientID      = "fX2JxdmntZWK0ixT"
	clientSecret  = "1Nn9AfDAjxrgJFJbKNWLeAyKGVGmINuXPPLHVXAvxAg=" //nolint:gosec
	baseURL       = "https://auth.tidal.com/v1/oauth2"
	meURL         = "https://login.tidal.com/oauth2/me"
	tokenFileName = "tidal.json"
)

var (
	ErrUnauthorized     = errors.New("auth: unauthorized")
	ErrLoginLinkExpired = errors.New("auth: login link has expired")
	ErrLoginInProgress  = errors.New("auth: another login flow is in progress")
)

type Auth struct {
	transport   http.RoundTripper
	authFile    fs.AuthFile
	credentials atomic.Pointer[Credentials]
	updates     *semaphore.Weighted
}

type Credentials struct {
	Token        string
	CountryCode  string
	RefreshToken string
	ExpiresAt    time.Time
}

func New(logger zerolog.Logger, dir string, transport http.RoundTripper) (*Auth, error) {
	authFile := fs.AuthFileFrom(dir, tokenFileName)
	content, err := authFile.Read()
	if nil != err {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read auth credentials file: %v", err)
		}
		// can be ignored as it will be filled with defaults
		logger.Debug().Msg("auth credentials file not found. Using defaults.")
	}

	creds := &Credentials{
		Token:        "",
		RefreshToken: "",
		ExpiresAt:    time.Time{},
		CountryCode:  "",
	}
	if content != nil {
		creds = &Credentials{
			Token:        content.Token,
			RefreshToken: content.RefreshToken,
			ExpiresAt:    time.Unix(content.ExpiresAt, 0),
			CountryCode:  content.CountryCode,
		}
	}

	a := &Auth{
		transport:   transport,
		credentials: atomic.Pointer[Credentials]{},
		authFile:    authFile,
		updates:     semaphore.NewWeighted(1),
	}
	a.credentials.Store(creds)

	return a, nil
}

func (a *Auth) Credentials() *Credentials {
	if creds := a.credentials.Load(); creds != nil {
		return new(*creds)
	}

	return new(Credentials)
}

// saveCredentials is called with the update permit held.
func (a *Auth) saveCredentials(creds *Credentials) error {
	if err := a.authFile.Write(fs.AuthFileContent{
		Token:        creds.Token,
		RefreshToken: creds.RefreshToken,
		ExpiresAt:    creds.ExpiresAt.Unix(),
		CountryCode:  creds.CountryCode,
	}); nil != err {
		return fmt.Errorf("write credentials to file: %w", err)
	}

	a.credentials.Store(creds)

	return nil
}

func (a *Auth) saveLoginCredentials(ctx context.Context, creds *Credentials) error {
	if err := a.updates.Acquire(ctx, 1); nil != err {
		return fmt.Errorf("wait to save login credentials: %w", err)
	}
	defer a.updates.Release(1)

	return a.saveCredentials(creds)
}

func extractExpiresAt(accessToken string) (time.Time, error) {
	splits := strings.SplitN(accessToken, ".", 3)
	if len(splits) != 3 {
		return time.Time{}, fmt.Errorf("unexpected access token format: %s", accessToken)
	}

	var obj struct {
		ExpiresAt int64 `json:"exp"`
	}
	payload := strings.NewReader(splits[1])
	dec := base64.NewDecoder(base64.RawURLEncoding, payload)
	if err := json.UnmarshalRead(dec, &obj); nil != err {
		return time.Time{}, fmt.Errorf("decode access token payload: %v", err)
	}

	return time.Unix(obj.ExpiresAt, 0).UTC(), nil
}
