package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const (
	httpsScheme                = "https"
	openAPIBaseURL             = "https://openapi.tidal.com/v2"
	trackAPIFormat             = "https://api.tidal.com/v1/tracks/%s"
	trackCreditsAPIFormat      = openAPIBaseURL + "/tracks/%s/relationships/credits"
	trackLyricsAPIFormat       = "https://api.tidal.com/v1/tracks/%s/lyrics"
	albumAPIFormat             = "https://api.tidal.com/v1/albums/%s"
	playlistAPIFormat          = "https://api.tidal.com/v1/playlists/%s"
	trackStreamAPIFormat       = openAPIBaseURL + "/trackManifests/%s"
	albumItemsCreditsAPIFormat = "https://api.tidal.com/v1/albums/%s/items/credits" //nolint:gosec
	playlistItemsAPIFormat     = "https://api.tidal.com/v1/playlists/%s/items"
	mixItemsAPIFormat          = "https://api.tidal.com/v1/mixes/%s/items"
	coverURLFormat             = "https://resources.tidal.com/images/%s/1280x1280.jpg"
	pageSize                   = 100
	artistCreditsPageSize      = 50
	maxChunkParts              = 10
	singlePartChunkSize        = 1024 * 1024
)

var (
	ErrTooManyRequests           = errors.New("downloader: too many requests")
	ErrUnsupportedArtistLinkKind = errors.New("downloader: artist link kind is not supported")
	ErrUnsupportedVideoLinkKind  = errors.New("downloader: video link kind is not supported")
)

type ListTrackMeta struct {
	AlbumID      string
	AlbumTitle   string
	ISRC         string
	Copyright    string
	Artist       string
	Artists      []types.TrackArtist
	CoverID      string
	Duration     int
	ID           string
	Title        string
	TrackNumber  int
	Version      *string
	VolumeNumber int
}

type Downloader struct {
	transport http.RoundTripper
	dir       fs.DownloadsDir
	auth      *auth.Auth
	conf      config.Downloader
	cache     *cache.Cache
}

func New(
	dir fs.DownloadsDir,
	conf config.Downloader,
	auth *auth.Auth,
	cache *cache.Cache,
	transport http.RoundTripper,
) *Downloader {
	return &Downloader{
		transport: transport,
		dir:       dir,
		conf:      conf,
		auth:      auth,
		cache:     cache,
	}
}

func (d *Downloader) Download(
	ctx context.Context,
	logger zerolog.Logger,
	link types.Link,
	onStart func(string) error,
) error {
	switch link.Kind {
	case types.LinkKindArtistCredits:
		return d.artistCredits(ctx, logger, link.ID, onStart)
	case types.LinkKindAlbum:
		return d.album(ctx, logger, link.ID, onStart)
	case types.LinkKindTrack:
		return d.track(ctx, logger, link.ID, onStart)
	case types.LinkKindMix:
		return d.mix(ctx, logger, link.ID, onStart)
	case types.LinkKindPlaylist:
		return d.playlist(ctx, logger, link.ID, onStart)
	case types.LinkKindArtist:
		return ErrUnsupportedArtistLinkKind
	case types.LinkKindVideo:
		return ErrUnsupportedVideoLinkKind
	case types.LinkKindUnknown:
	}

	return fmt.Errorf("unexpected link kind: %d", link.Kind)
}

func (d *Downloader) fetchListPagedItems(
	ctx context.Context,
	accessToken string,
	countryCode string,
	itemsURL string,
	offset int,
) ([]byte, error) {
	reqParams := make(url.Values, 3)
	reqParams.Add("countryCode", countryCode)
	reqParams.Add("limit", strconv.Itoa(pageSize))
	reqParams.Add("offset", strconv.Itoa(offset))

	reqURL, err := url.Parse(itemsURL)
	if nil != err {
		return nil, fmt.Errorf("parse page items url: %w", err)
	}

	reqURL.RawQuery = reqParams.Encode()

	return d.httpGet(
		ctx,
		accessToken,
		reqURL.String(),
	)
}

func (d *Downloader) httpGet(
	ctx context.Context,
	accessToken string,
	url string,
) (b []byte, err error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		url,
		nil,
	)
	if nil != err {
		return nil, fmt.Errorf("create get page items request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetPagedTracks) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send get paged tracks request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get page items response body: %w", closeErr))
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
		return nil, fmt.Errorf("unexpected response code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read paged items response body: %w", err)
	}

	return respBytes, nil
}
