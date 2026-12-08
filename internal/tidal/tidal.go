package tidal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/sethvargo/go-retry"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/downloader"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type Client struct {
	auth           *auth.Auth
	DownloadsDirFs fs.DownloadsDir
	dl             *downloader.Downloader
	cache          *cache.Cache
	transport      *http.Transport
}

func New(logger zerolog.Logger, credsDir, dlDir string, conf config.Tidal) (*Client, error) {
	proxy := http.ProxyFromEnvironment
	if proxyURL := conf.Proxy.URL(); proxyURL != nil {
		proxy = http.ProxyURL(proxyURL)
	}

	transport := httputil.NewTransport(proxy)
	a, err := auth.New(logger, credsDir, transport)
	if nil != err {
		return nil, fmt.Errorf("create auth: %w", err)
	}

	var (
		c       = cache.New()
		dlDirFs = fs.DownloadsDirFrom(dlDir)
		dl      = downloader.New(
			dlDirFs,
			conf.Downloader,
			a,
			c,
			transport,
		)
	)

	return &Client{
		auth:           a,
		dl:             dl,
		cache:          c,
		transport:      transport,
		DownloadsDirFs: dlDirFs,
	}, nil
}

// Close releases the cache and idle HTTP connections after client operations finish.
func (c *Client) Close() {
	if c.cache != nil {
		c.cache.Close()
	}
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

var (
	ErrTokenRefreshRequired      = errors.New("tidal: auth token refresh required")
	ErrTokenRefreshed            = errors.New("tidal: auth token refreshed")
	ErrLoginRequired             = errors.New("tidal: login required")
	ErrUnauthorized              = auth.ErrUnauthorized
	ErrLoginLinkExpired          = auth.ErrLoginLinkExpired
	ErrUnsupportedArtistLinkKind = downloader.ErrUnsupportedArtistLinkKind
	ErrUnsupportedVideoLinkKind  = downloader.ErrUnsupportedVideoLinkKind
)

func (c *Client) TryDownloadLink(
	ctx context.Context,
	logger zerolog.Logger,
	link types.Link,
	onStart func(string) error,
) error {
	if !types.ValidMediaID(link.ID) {
		return errors.New("invalid TIDAL media ID")
	}

	err := retry.Do(
		ctx,
		retry.WithMaxRetries(3, retry.NewFibonacci(1*time.Second)),
		func(ctx context.Context) error {
			if err := c.downloadLink(ctx, logger, link, onStart); nil != err {
				if errors.Is(err, context.Canceled) {
					return context.Canceled
				}

				if errors.Is(err, context.DeadlineExceeded) {
					logger.Debug().Msg("TIDAL download attempt timed out")

					return retry.RetryableError(context.DeadlineExceeded)
				}

				if errors.Is(err, ErrTokenRefreshRequired) {
					logger.Debug().Msg("Refreshing TIDAL token before retrying download")
					if err := c.auth.RefreshToken(ctx, logger); nil != err {
						if errors.Is(err, context.Canceled) {
							return context.Canceled
						}

						if errors.Is(err, context.DeadlineExceeded) {
							return retry.RetryableError(context.DeadlineExceeded)
						}

						if errors.Is(err, auth.ErrUnauthorized) {
							return ErrLoginRequired
						}

						return fmt.Errorf("refresh token: %w", err)
					}

					logger.Debug().Msg("TIDAL token refreshed")

					return retry.RetryableError(ErrTokenRefreshed)
				}

				if errors.Is(err, downloader.ErrUnsupportedArtistLinkKind) {
					return ErrUnsupportedArtistLinkKind
				}

				if errors.Is(err, downloader.ErrUnsupportedVideoLinkKind) {
					return ErrUnsupportedVideoLinkKind
				}

				return err
			}

			return nil
		},
	)
	if ctxErr := ctx.Err(); nil != ctxErr {
		return fmt.Errorf("download link: %w", ctxErr)
	}
	if nil != err {
		if errors.Is(err, ErrTokenRefreshed) {
			// Give it another chance to download the link even when max retries are reached.
			return c.downloadLink(ctx, logger, link, onStart)
		}

		// Make all error kinds handled in the retry loop above available to the caller as we want to handle them.
		return fmt.Errorf("download link after retries: %w", err)
	}

	return nil
}

func (c *Client) TryInitiateLoginFlow(
	ctx context.Context,
	logger zerolog.Logger,
) (*auth.LoginLink, <-chan error, error) {
	link, wait, err := c.auth.InitiateLoginFlow(ctx, logger)
	if nil != err {
		return nil, nil, fmt.Errorf("initiate login flow: %w", err)
	}

	return link, wait, nil
}

// AuthExpiresAt reports when the locally stored access token expires.
func (c *Client) AuthExpiresAt() time.Time {
	return c.auth.Credentials().ExpiresAt
}

// NormalizePathParts normalizes URL path parts by handling "browse" prefix and "u" suffix.
// This is used to support both old and new TIDAL link formats.
// Returns a new slice without modifying the input.
func NormalizePathParts(path string) []string {
	pathParts := strings.SplitN(strings.Trim(path, "/"), "/", 4)
	result := make([]string, 0, len(pathParts))

	// Remove "browse" prefix if present
	startIdx := 0
	if len(pathParts) > 0 && pathParts[0] == "browse" {
		startIdx = 1
	}

	for _, part := range pathParts[startIdx:] {
		if part != "" {
			result = append(result, part)
		}
	}

	// Remove "u" suffix if present (must be the last element)
	if len(result) == 3 && result[len(result)-1] == "u" {
		result = result[:len(result)-1]
	}

	return result
}

func ParseLink(l string) (types.Link, error) {
	u, err := url.Parse(l)
	if err != nil {
		return types.Link{}, fmt.Errorf("parse tidal link: %w", err)
	}

	var (
		id   string
		kind types.LinkKind
	)

	pathParts := NormalizePathParts(u.Path)

	if len(pathParts) < 2 {
		return types.Link{}, errors.New("tidal link is missing a media id")
	}

	id = pathParts[1]

	switch k := pathParts[0]; k {
	case "mix":
		kind = types.LinkKindMix
	case "playlist":
		kind = types.LinkKindPlaylist
	case "album":
		kind = types.LinkKindAlbum
	case "track":
		kind = types.LinkKindTrack
	case "artist":
		kind = types.LinkKindArtist
	case "credits":
		kind = types.LinkKindArtistCredits
	case "video":
		kind = types.LinkKindVideo
	default:
		return types.Link{}, fmt.Errorf("unexpected tidal link media type: %q", k)
	}

	return types.Link{Kind: kind, ID: id}, nil
}

func (c *Client) downloadLink(
	ctx context.Context,
	logger zerolog.Logger,
	link types.Link,
	onStart func(string) error,
) error {
	creds := c.auth.Credentials()

	if creds.ExpiresAt.IsZero() {
		return ErrLoginRequired
	}

	if time.Now().Add(10 * time.Minute).After(creds.ExpiresAt) {
		return ErrTokenRefreshRequired
	}

	if err := c.dl.Download(ctx, logger, link, onStart); nil != err {
		return fmt.Errorf("download link: %w", err)
	}

	return nil
}
