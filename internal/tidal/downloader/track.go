package downloader

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/samber/lo"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/must"
	"github.com/xeptore/tidalgram/internal/ptr"
	"github.com/xeptore/tidalgram/internal/ratelimit"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type TrackMeta struct {
	Artist       string
	AlbumID      string
	AlbumTitle   string
	Artists      []types.TrackArtist
	ISRC         string
	Copyright    string
	CoverID      string
	Duration     int
	Title        string
	TrackNumber  int
	Version      *string
	VolumeNumber int
}

func (d *Downloader) track(ctx context.Context, logger zerolog.Logger, id string) (err error) {
	creds := d.auth.Credentials()
	track, err := d.fetchTrackMeta(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get track meta: %w", err)
	}

	trackFs := d.dir.Track(id)
	exists, statErr := trackFs.Cover.IsDownloaded()
	if nil != statErr {
		logger.Error().Err(statErr).Msg("Failed to check if track cover exists")
		return fmt.Errorf("check if track cover exists: %v", statErr)
	}

	if !exists {
		coverBytes, err := d.fetchCover(
			ctx,
			logger,
			creds.Token,
			track.CoverID,
		)
		if nil != err {
			return fmt.Errorf("get track cover: %w", err)
		}
		if err := trackFs.Cover.Write(coverBytes); nil != err {
			logger.Error().Err(err).Msg("Failed to write track cover")
			return fmt.Errorf("write track cover: %v", err)
		}
	}

	//nolint:wrapcheck // SaveTrack reports the failed file operation.
	return fs.SaveTrack(trackFs.Path, trackFs.InfoFile, func() (types.StoredTrack, error) {
		ext, quality, err := d.downloadTrack(
			ctx,
			logger,
			creds.Token,
			id,
			trackFs.Path,
		)
		if nil != err {
			return types.StoredTrack{}, fmt.Errorf("download track: %w", err)
		}

		trackCredits, err := d.fetchTrackCredits(
			ctx,
			logger,
			creds.Token,
			id,
		)
		if nil != err {
			return types.StoredTrack{}, fmt.Errorf("get track credits: %w", err)
		}

		trackLyrics, err := d.downloadTrackLyrics(
			ctx,
			logger,
			creds.Token,
			creds.CountryCode,
			id,
		)
		if nil != err {
			return types.StoredTrack{}, fmt.Errorf("download track lyrics: %w", err)
		}

		album, err := d.fetchAlbumMeta(
			ctx,
			logger,
			creds.Token,
			creds.CountryCode,
			track.AlbumID,
		)
		if nil != err {
			return types.StoredTrack{}, fmt.Errorf("get album meta: %w", err)
		}

		attrs := TrackEmbeddedAttrs{
			LeadArtist:   track.Artist,
			Album:        track.AlbumTitle,
			AlbumArtist:  album.Artist,
			Artists:      track.Artists,
			Copyright:    track.Copyright,
			CoverPath:    trackFs.Cover.Path,
			ISRC:         track.ISRC,
			ReleaseDate:  album.ReleaseDate,
			Title:        track.Title,
			TrackNumber:  track.TrackNumber,
			TotalTracks:  album.TotalTracks,
			Version:      track.Version,
			VolumeNumber: track.VolumeNumber,
			TotalVolumes: album.TotalVolumes,
			Credits:      *trackCredits,
			Lyrics:       trackLyrics,
			Ext:          ext,
		}
		if err := embedTrackAttributes(
			ctx,
			logger,
			trackFs.Path,
			attrs,
		); nil != err {
			return types.StoredTrack{}, fmt.Errorf("embed track attributes: %w", err)
		}

		return types.StoredTrack{
			Artists:      track.Artists,
			Title:        track.Title,
			TrackNumber:  track.TrackNumber,
			VolumeNumber: track.VolumeNumber,
			Duration:     track.Duration,
			Version:      track.Version,
			CoverID:      track.CoverID,
			Ext:          ext,
			Quality:      quality,
			AlbumTitle:   album.Title,
			ReleaseDate:  album.ReleaseDate,
		}, nil
	})
}

func (d *Downloader) fetchTrackMeta(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (m *TrackMeta, err error) {
	trackURL := fmt.Sprintf(trackAPIFormat, id)
	reqURL, err := url.Parse(trackURL)
	must.NilErr(err)

	reqParams := make(url.Values, 1)
	reqParams.Add("countryCode", countryCode)
	reqURL.RawQuery = reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get track info request")
		return nil, fmt.Errorf("create get track info request: %w", err)
	}

	req.Header.Add("Accept", "application/json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{Transport: d.transport, Timeout: 5 * time.Second} //nolint:exhaustruct_v5
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get track info request")
		return nil, fmt.Errorf("send get track info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get track info response body")
			err = errors.Join(err, fmt.Errorf("close get track info response body: %w", closeErr))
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
		logger.Error().Err(err).Msg("Failed to read 200 response body")
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		Duration     int    `json:"duration"`
		Title        string `json:"title"`
		TrackNumber  int    `json:"trackNumber"`
		VolumeNumber int    `json:"volumeNumber"`
		Copyright    string `json:"copyright"`
		ISRC         string `json:"isrc"`
		Artist       struct {
			Name string `json:"name"`
		} `json:"artist"`
		Artists []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"artists"`
		Album struct {
			ID      int    `json:"id"`
			CoverID string `json:"cover"`
			Title   string `json:"title"`
		} `json:"album"`
		Version *string `json:"version"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode track info 200 response body")
		return nil, fmt.Errorf("decode track info 200 response body: %w", err)
	}

	artists := make([]types.TrackArtist, len(respBody.Artists))
	for i, artist := range respBody.Artists {
		switch artist.Type {
		case types.ArtistTypeMain, types.ArtistTypeFeatured:
		default:
			logger.Error().Str("artist_type", artist.Type).Msg("Unexpected artist type")
			return nil, fmt.Errorf(
				"unexpected artist type: %s, expected: %s or %s",
				artist.Type,
				types.ArtistTypeMain,
				types.ArtistTypeFeatured,
			)
		}
		artists[i] = types.TrackArtist{Name: artist.Name, Type: artist.Type}
	}

	track := TrackMeta{
		Artist:       respBody.Artist.Name,
		AlbumID:      strconv.Itoa(respBody.Album.ID),
		AlbumTitle:   respBody.Album.Title,
		Artists:      artists,
		ISRC:         respBody.ISRC,
		Copyright:    respBody.Copyright,
		CoverID:      respBody.Album.CoverID,
		Duration:     respBody.Duration,
		Title:        respBody.Title,
		TrackNumber:  respBody.TrackNumber,
		Version:      respBody.Version,
		VolumeNumber: respBody.VolumeNumber,
	}

	return &track, nil
}

func (d *Downloader) downloadTrack(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	id string,
	fileName string,
) (ext string, quality string, err error) {
	logger = logger.With().Str("file_name", fileName).Logger()

	stream, ext, quality, err := d.fetchStream(
		ctx,
		logger,
		accessToken,
		id,
	)
	if nil != err {
		return "", "", fmt.Errorf("get track stream: %w", err)
	}

	timer := time.NewTimer(ratelimit.TrackDownloadDelay())
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return "", "", fmt.Errorf("wait to download track: %w", ctx.Err())
	}

	if err := stream.saveTo(
		ctx,
		logger,
		d.transport,
		accessToken,
		fileName,
	); nil != err {
		return "", "", fmt.Errorf("download track: %w", err)
	}

	return ext, quality, nil
}

func (d *Downloader) fetchTrackCredits(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	id string,
) (*types.TrackCredits, error) {
	cachedTrackCredits, err := d.cache.TrackCredits.Fetch(
		ctx,
		id,
		cache.DefaultTrackCreditsTTL,
		func() (*types.TrackCredits, error) {
			return d.downloadTrackCredits(
				ctx,
				logger,
				accessToken,
				id,
			)
		},
	)
	if nil != err {
		return nil, fmt.Errorf("get track credits: %w", err)
	}

	return cachedTrackCredits, nil
}

func (d *Downloader) downloadTrackCredits(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	id string,
) (c *types.TrackCredits, err error) {
	reqParams := make(url.Values, 1)
	reqParams.Add("include", "credits,credits.artist,credits.category")

	pageURL, err := url.Parse(fmt.Sprintf(trackCreditsAPIFormat, id))
	if nil != err {
		logger.Error().Err(err).Msg("Failed to parse track credits URL")
		return nil, fmt.Errorf("parse track credits url: %v", err)
	}
	pageURL.RawQuery = reqParams.Encode()

	var included []trackCreditsIncludedItem
	for page := 0; ; page++ {
		const maxCreditsPages = 32
		if page >= maxCreditsPages {
			return nil, errors.New("track credits exceed page limit")
		}
		logger := logger.With().Int("page", page).Logger()

		pageIncluded, next, err := d.fetchTrackCreditsPage(
			ctx,
			logger,
			accessToken,
			pageURL.String(),
		)
		if nil != err {
			return nil, fmt.Errorf("fetch track credits page: %w", err)
		}
		included = append(included, pageIncluded...)

		if len(next) == 0 {
			break
		}

		pageURL, err = absoluteOpenAPIURL(next)
		if nil != err {
			logger.Error().Err(err).Str("next", next).Msg("Failed to resolve track credits next page URL")
			return nil, fmt.Errorf("resolve track credits next page url: %v", err)
		}
	}

	return new(trackCreditsFromIncluded(included)), nil
}

func (d *Downloader) fetchTrackCreditsPage(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	pageURL string,
) (included []trackCreditsIncludedItem, next string, err error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		pageURL,
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get track credits request")
		return nil, "", fmt.Errorf("create get track credits request %s: %w", pageURL, err)
	}

	req.Header.Add("Accept", "application/vnd.api+json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetTrackCredits) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get track credits request")
		return nil, "", fmt.Errorf("send get track credits request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get track credits response body")
			err = errors.Join(err, fmt.Errorf("close get track credits response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 401 response body")
			return nil, "", fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			logger.Error().
				Err(expiredErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token expired")

			return nil, "", fmt.Errorf("check if 401 response is token expired: %v", expiredErr)
		}

		if expired {
			return nil, "", auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			logger.Error().
				Err(invalidErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token invalid")

			return nil, "", fmt.Errorf("check if 401 response is token invalid: %v", invalidErr)
		}

		if invalid {
			return nil, "", auth.ErrUnauthorized
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 401 response")

		return nil, "", fmt.Errorf("unexpected 401 response with body: %s", string(respBytes))
	case http.StatusTooManyRequests:
		return nil, "", ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 403 response body")
			return nil, "", fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			logger.Error().
				Err(rateLimitedErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 403 response is too many requests")

			return nil, "", fmt.Errorf("check if 403 response is too many requests: %v", rateLimitedErr)
		}

		if rateLimited {
			return nil, "", ErrTooManyRequests
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 403 response")

		return nil, "", fmt.Errorf("unexpected 403 response with body: %s", string(respBytes))
	default:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", code).Msg("Failed to read response body")
			return nil, "", fmt.Errorf("read response body: %w", err)
		}

		logger.Error().Int("status_code", code).Bytes("response_body", respBytes).Msg("Unexpected response status code")

		return nil, "", fmt.Errorf("unexpected status code %d with body: %s", code, string(respBytes))
	}

	respBytes, err := io.ReadAll(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read 200 response body")
		return nil, "", fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		Included []trackCreditsIncludedItem `json:"included"`
		Links    struct {
			Next string `json:"next"`
		} `json:"links"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode track credits 200 response body")
		return nil, "", fmt.Errorf("decode track credits 200 response body: %w", err)
	}

	return respBody.Included, respBody.Links.Next, nil
}

func absoluteOpenAPIURL(pathAndQuery string) (*url.URL, error) {
	if strings.HasPrefix(pathAndQuery, "/") && !strings.HasPrefix(pathAndQuery, "//") {
		if strings.HasPrefix(pathAndQuery, "/v2/") {
			pathAndQuery = "https://openapi.tidal.com" + pathAndQuery
		} else {
			pathAndQuery = openAPIBaseURL + pathAndQuery
		}
	}

	u, err := url.Parse(pathAndQuery)
	if nil != err {
		return nil, errors.New("invalid OpenAPI page URL")
	}
	if u.Scheme != httpsScheme || u.User != nil ||
		(u.Host != "openapi.tidal.com" && u.Host != "openapi.tidal.com:443") || u.Fragment != "" {
		return nil, errors.New("untrusted OpenAPI page destination")
	}

	return u, nil
}

const (
	creditRoleProducer           = "Producer"
	creditRoleCoProducer         = "Co-Producer"
	creditRoleAdditionalProducer = "Additional Producer"
	creditRoleComposer           = "Composer"
	creditRoleLyricist           = "Lyricist"
	creditRoleEngineer           = "Engineer"
	creditCategorySongwriter     = "Songwriter"
	creditCategoryProducer       = creditRoleProducer
	creditCategoryEngineer       = creditRoleEngineer
)

type trackCreditsIncludedItem struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		Name string `json:"name"`
		Role string `json:"role"`
	} `json:"attributes"`
	Relationships struct {
		Artist *struct {
			Data *struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"data"`
		} `json:"artist"`
		Category *struct {
			Data *struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"data"`
		} `json:"category"`
	} `json:"relationships"`
}

func trackCreditsFromIncluded(included []trackCreditsIncludedItem) types.TrackCredits {
	categories := make(map[string]string)
	artists := make(map[string]string)
	for _, item := range included {
		switch item.Type {
		case "artistRoles":
			categories[item.ID] = item.Attributes.Name
		case "artists":
			artists[item.ID] = item.Attributes.Name
		}
	}

	var out types.TrackCredits
	for _, item := range included {
		if item.Type != "credits" {
			continue
		}

		name := item.Attributes.Name
		if nil != item.Relationships.Artist && nil != item.Relationships.Artist.Data {
			if artistName := artists[item.Relationships.Artist.Data.ID]; len(artistName) > 0 {
				name = artistName
			}
		}

		category := ""
		if nil != item.Relationships.Category && nil != item.Relationships.Category.Data {
			category = categories[item.Relationships.Category.Data.ID]
		}

		appendTrackCredit(
			&out,
			item.Attributes.Role,
			category,
			name,
		)
	}

	return out
}

func appendTrackCredit(out *types.TrackCredits, role, category, name string) {
	switch role {
	case creditRoleProducer, creditRoleCoProducer:
		out.Producers = append(out.Producers, name)
	case creditRoleAdditionalProducer:
		out.AdditionalProducers = append(out.AdditionalProducers, name)
	case creditRoleComposer, "Music", "Author", "Writer":
		out.Composers = append(out.Composers, name)
	case creditRoleLyricist:
		out.Lyricists = append(out.Lyricists, name)
	case "Mixing Engineer", "Mastering Engineer", "Recording Engineer", "Sound Engineer", creditRoleEngineer, "Remixer":
		out.Engineers = append(out.Engineers, name)
	case "Arranger", "Orchestrator":
		out.Arrangers = append(out.Arrangers, name)
	case "Music Publisher", "Publisher":
		out.Publishers = append(out.Publishers, name)
	default:
		switch category {
		case creditCategorySongwriter:
			out.Composers = append(out.Composers, name)
		case creditCategoryProducer:
			out.Producers = append(out.Producers, name)
		case creditCategoryEngineer:
			out.Engineers = append(out.Engineers, name)
		}
	}
}

func (d *Downloader) downloadTrackLyrics(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (l string, err error) {
	trackLyricsURL := fmt.Sprintf(trackLyricsAPIFormat, id)
	reqURL, err := url.Parse(trackLyricsURL)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to parse track lyrics URL")
		return "", fmt.Errorf("parse track lyrics url %s: %v", trackLyricsURL, err)
	}

	reqParams := make(url.Values, 2)
	reqParams.Add("countryCode", countryCode)
	reqParams.Add("includeContributors", "true")
	reqURL.RawQuery = reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get track lyrics request")
		return "", fmt.Errorf("create get track lyrics request %s: %w", reqURL.String(), err)
	}

	req.Header.Add("Accept", "application/json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport: d.transport,
		Timeout:   time.Duration(d.conf.Timeouts.GetTrackLyrics) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get track lyrics request")
		return "", fmt.Errorf("send get track lyrics request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get track lyrics response body")
			err = errors.Join(err, fmt.Errorf("close get track lyrics response body: %v", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", nil
	case http.StatusUnauthorized:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 401 response body")
			return "", fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			logger.Error().
				Err(expiredErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token expired")

			return "", fmt.Errorf("check if 401 response is token expired: %v", expiredErr)
		}

		if expired {
			return "", auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			logger.Error().
				Err(invalidErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 401 response is token invalid")

			return "", fmt.Errorf("check if 401 response is token invalid: %v", invalidErr)
		}

		if invalid {
			return "", auth.ErrUnauthorized
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 401 response")

		return "", fmt.Errorf("unexpected 401 response with body: %s", string(respBytes))
	case http.StatusTooManyRequests:
		return "", ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Msg("Failed to read 403 response body")
			return "", fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			logger.Error().
				Err(rateLimitedErr).
				Bytes("response_body", respBytes).
				Msg("Failed to check if 403 response is too many requests")

			return "", fmt.Errorf("check if 403 response is too many requests: %v", rateLimitedErr)
		}

		if rateLimited {
			return "", ErrTooManyRequests
		}

		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected 403 response")

		return "", fmt.Errorf("unexpected 403 response with body: %s", string(respBytes))
	default:
		respBytes, err := io.ReadAll(resp.Body)
		if nil != err {
			logger.Error().Err(err).Int("status_code", code).Msg("Failed to read response body")
			return "", fmt.Errorf("read response body: %w", err)
		}

		logger.Error().Int("status_code", code).Bytes("response_body", respBytes).Msg("Unexpected response status code")

		return "", fmt.Errorf("unexpected status code %d with body: %s", code, string(respBytes))
	}

	respBytes, err := io.ReadAll(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read 200 response body")
		return "", fmt.Errorf("read 200 response body: %w", err)
	}

	var body struct {
		Subtitles jsontext.Value `json:"subtitles"`
		Lyrics    jsontext.Value `json:"lyrics"`
	}
	if err := json.Unmarshal(respBytes, &body); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Invalid track lyrics 200 response json")
		return "", fmt.Errorf("decode track lyrics response: %w", err)
	}

	value := body.Subtitles
	if value.Kind() != '"' {
		value = body.Lyrics
	}
	if value.Kind() != '"' {
		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected track lyrics 200 response")
		return "", fmt.Errorf("unexpected track lyrics 200 response: %s", string(respBytes))
	}

	var lyrics string
	if err := json.Unmarshal(value, &lyrics); nil != err {
		return "", fmt.Errorf("decode track lyrics: %w", err)
	}

	return lyrics, nil
}

type TrackCreditsResponse []struct {
	Type         string `json:"type"`
	Contributors []struct {
		Name string `json:"name"`
		ID   int    `json:"id"`
	} `json:"contributors"`
}

func (t TrackCreditsResponse) toTrackCredits() types.TrackCredits {
	var out types.TrackCredits
	for _, v := range t {
		switch v.Type {
		case creditRoleProducer:
			for _, v := range v.Contributors {
				out.Producers = append(out.Producers, v.Name)
			}
		case creditRoleComposer:
			for _, v := range v.Contributors {
				out.Composers = append(out.Composers, v.Name)
			}
		case creditRoleLyricist:
			for _, v := range v.Contributors {
				out.Lyricists = append(out.Lyricists, v.Name)
			}
		case creditRoleAdditionalProducer:
			for _, v := range v.Contributors {
				out.AdditionalProducers = append(out.AdditionalProducers, v.Name)
			}
		}
	}

	return out
}

type TrackEmbeddedAttrs struct {
	LeadArtist   string
	Album        string
	AlbumArtist  string
	Artists      []types.TrackArtist
	Copyright    string
	CoverPath    string
	ISRC         string
	ReleaseDate  time.Time
	Title        string
	TrackNumber  int
	TotalTracks  int
	Version      *string
	VolumeNumber int
	TotalVolumes int
	Credits      types.TrackCredits
	Lyrics       string
	Ext          string
}

func (t TrackEmbeddedAttrs) toDict() *zerolog.Event {
	return zerolog.
		Dict().
		Str("lead_artist", t.LeadArtist).
		Str("album", t.Album).
		Str("album_artist", t.AlbumArtist).
		Strs("artists", lo.Map(t.Artists, func(a types.TrackArtist, _ int) string { return a.Name })).
		Str("copyright", t.Copyright).
		Str("cover_path", t.CoverPath).
		Str("isrc", t.ISRC).
		Time("release_date", t.ReleaseDate).
		Str("title", t.Title).
		Int("track_number", t.TrackNumber).
		Int("total_tracks", t.TotalTracks).
		Int("volume_number", t.VolumeNumber).
		Int("total_volumes", t.TotalVolumes).
		Dict("credits", t.Credits.ToDict()).
		Str("lyrics", t.Lyrics).
		Str("version", ptr.ValueOr(t.Version, "<nil>")).
		Str("ext", t.Ext)
}

func embedTrackAttributes(
	ctx context.Context,
	logger zerolog.Logger,
	trackFilePath string,
	attrs TrackEmbeddedAttrs,
) (err error) {
	logger = logger.With().Str("track_file_path", trackFilePath).Dict("attrs", attrs.toDict()).Logger()

	metaTags := []string{
		"artist=" + types.JoinArtists(attrs.Artists),
		"lead_performer=" + attrs.LeadArtist,
		"title=" + attrs.Title,
		"album=" + attrs.Album,
		"album_artist=" + attrs.AlbumArtist,
		"copyright=" + attrs.Copyright,
		"isrc=" + attrs.ISRC,
		"track=" + strconv.Itoa(attrs.TrackNumber),
		"tracktotal=" + strconv.Itoa(attrs.TotalTracks),
		"disc=" + strconv.Itoa(attrs.VolumeNumber),
		"disctotal=" + strconv.Itoa(attrs.TotalVolumes),
		"date=" + attrs.ReleaseDate.Format(time.DateOnly),
		"year=" + strconv.Itoa(attrs.ReleaseDate.Year()),
		"lyrics=" + lo.Ternary(len(attrs.Lyrics) == 0, "", attrs.Lyrics),
	}

	if len(attrs.Credits.Composers) > 0 {
		metaTags = append(metaTags, "composer="+types.JoinNames(attrs.Credits.Composers))
	}
	if len(attrs.Credits.Lyricists) > 0 {
		metaTags = append(metaTags, "lyricist="+types.JoinNames(attrs.Credits.Lyricists))
	}
	if len(attrs.Credits.Producers) > 0 {
		metaTags = append(metaTags, "producer="+types.JoinNames(attrs.Credits.Producers))
	}
	if len(attrs.Credits.AdditionalProducers) > 0 {
		metaTags = append(
			metaTags,
			"coproducer="+types.JoinNames(attrs.Credits.AdditionalProducers),
		)
	}
	if len(attrs.Credits.Engineers) > 0 {
		metaTags = append(metaTags, "engineer="+types.JoinNames(attrs.Credits.Engineers))
	}
	if len(attrs.Credits.Arrangers) > 0 {
		metaTags = append(metaTags, "arranger="+types.JoinNames(attrs.Credits.Arrangers))
	}
	if len(attrs.Credits.Publishers) > 0 {
		metaTags = append(metaTags, "publisher="+types.JoinNames(attrs.Credits.Publishers))
	}

	if nil != attrs.Version {
		metaTags = append(metaTags, "version="+*attrs.Version)
	}

	metaArgs := make([]string, 0, len(metaTags)*2)
	for _, tag := range metaTags {
		metaArgs = append(metaArgs, "-metadata", tag)
	}

	if err := ctx.Err(); nil != err {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	outputDir, err := os.MkdirTemp(filepath.Dir(trackFilePath), ".tidal-tag-*")
	if nil != err {
		return fmt.Errorf("create ffmpeg output directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(outputDir); nil != removeErr {
			err = errors.Join(err, fmt.Errorf("remove ffmpeg output directory: %w", removeErr))
		}
	}()
	trackFilenameExt := filepath.Join(outputDir, "track."+attrs.Ext)

	args := make([]string, 0, 18+len(metaArgs)+1)
	args = append(
		args,
		"-nostdin", "-v", "error",
		"-protocol_whitelist", "file",
		"-format_whitelist", "mov,flac",
		"-i",
		trackFilePath,
		"-protocol_whitelist", "file",
		"-f", "image2",
		"-i",
		attrs.CoverPath,
		"-map",
		"0:a",
		"-map",
		"1",
		"-c",
		"copy",
		"-disposition:v",
		"attached_pic",
	)
	args = append(args, metaArgs...)
	args = append(args, trackFilenameExt)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} //nolint:exhaustruct_v5

	cmd.Cancel = func() error {
		proc := cmd.Process
		if proc == nil {
			return os.ErrProcessDone
		}

		// Kill the process group so child processes cannot keep Wait blocked.
		err := syscall.Kill(-proc.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		if nil != err {
			return fmt.Errorf("kill ffmpeg process group: %w", err)
		}

		return nil
	}

	logger.Debug().Strs("args", args).Msg("Running ffmpeg")

	var (
		stdOut bytes.Buffer
		stdErr bytes.Buffer
	)

	cmd.Stdout = &stdOut
	cmd.Stderr = &stdErr

	runErr := cmd.Run()
	if err := ctx.Err(); nil != err {
		return fmt.Errorf("embed track attributes canceled: %w", err)
	}
	if err := runErr; nil != err {
		if errors.Is(err, exec.ErrNotFound) {
			logger.Error().Err(err).Msg("ffmpeg not found")
			return fmt.Errorf("ffmpeg not found: %v", err)
		}

		logger.Error().Err(err).Str("stderr", stdErr.String()).Msg("ffmpeg failed")

		return fmt.Errorf("write track attributes using ffmpeg (%w): %s", err, stdErr.String())
	}

	if err := os.Rename(trackFilenameExt, trackFilePath); nil != err {
		logger.Error().Err(err).Msg("Failed to rename track file")
		return fmt.Errorf("rename track file: %v", err)
	}

	return nil
}
