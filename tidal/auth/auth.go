package auth

import (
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

	"github.com/xeptore/tidalgram/tidal/fs"
)

const (
	clientID      = "fX2JxdmntZWK0ixT"
	clientSecret  = "1Nn9AfDAjxrgJFJbKNWLeAyKGVGmINuXPPLHVXAvxAg=" //nolint:gosec
	baseURL       = "https://auth.tidal.com/v1/oauth2"
	meURL         = "https://login.tidal.com/oauth2/me"
	tokenFileName = "tidal.json"
)

var (
	ErrUnauthorized     = errors.New("unauthorized")
	ErrLoginLinkExpired = errors.New("login link has expired")
	ErrLoginInProgress  = errors.New("another login flow is in progress")
)

type Auth struct {
	transport   http.RoundTripper
	authFile    fs.AuthFile
	credentials atomic.Pointer[Credentials]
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
	}
	a.credentials.Store(creds)

	return a, nil
}

func (a *Auth) Credentials() *Credentials {
	return a.credentials.Load()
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
