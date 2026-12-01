package downloader

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/mathutil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type AlbumTrackMeta struct {
	Artist       string
	Artists      []types.TrackArtist
	Duration     int
	ID           string
	Title        string
	Copyright    string
	ISRC         string
	TrackNumber  int
	Version      *string
	VolumeNumber int
	Credits      types.TrackCredits
}

func (d *Downloader) album(ctx context.Context, logger zerolog.Logger, id string) error {
	logger.Debug().Msg("Downloading album")

	creds := d.auth.Credentials()
	album, err := d.fetchAlbumMeta(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get album meta: %w", err)
	}

	volumes, err := d.fetchAlbumVolumes(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
		album.TotalVolumes,
	)
	if nil != err {
		return fmt.Errorf("get album volumes: %w", err)
	}

	albumFs := d.dir.Album(id)
	if slices.ContainsFunc(volumes, func(tracks []AlbumTrackMeta) bool { return len(tracks) > 0 }) {
		exists, statErr := albumFs.Cover.IsDownloaded()
		if nil != statErr {
			logger.Error().Err(statErr).Msg("Failed to check if track cover file exists")
			return fmt.Errorf("check if track cover file exists: %v", statErr)
		}

		if !exists {
			coverBytes, err := d.fetchCover(
				ctx,
				logger,
				creds.Token,
				album.CoverID,
			)
			if nil != err {
				return fmt.Errorf("get album cover: %w", err)
			}
			if err := albumFs.Cover.Write(coverBytes); nil != err {
				logger.Error().Err(err).Msg("Failed to write album cover")
				return fmt.Errorf("write album cover: %v", err)
			}
		}
	}

	for _, volTracks := range volumes {
		for _, track := range volTracks {
			d.cache.TrackCredits.Set(track.ID, &track.Credits, cache.DefaultTrackCreditsTTL)
		}
	}

	var (
		albumVolumeTrackIDs = mathutil.MakeAlbumShape[AlbumTrackMeta, string](volumes)
		wg, wgctx           = errgroup.WithContext(ctx)
	)

	wg.SetLimit(max(1, d.conf.Concurrency.AlbumTracks))

	seen := make(map[string]struct{})
schedule:
	for volIdx, tracks := range volumes {
		volNum := volIdx + 1
		for trackIdx, track := range tracks {
			albumVolumeTrackIDs[volIdx][trackIdx] = track.ID
			if _, exists := seen[track.ID]; exists {
				continue
			}
			seen[track.ID] = struct{}{}

			if nil != wgctx.Err() {
				break schedule
			}

			wg.Go(func() (err error) {
				if err := wgctx.Err(); nil != err {
					return fmt.Errorf("start download worker: %w", err)
				}

				logger := logger.With().Int("volume_index", volIdx).Int("track_index", trackIdx).Str("track_id", track.ID).Logger()

				trackFs := albumFs.Track(volNum, track.ID)

				return fs.SaveTrack(trackFs.Path, trackFs.InfoFile, func() (types.StoredAlbumTrack, error) {
					trackLyrics, err := d.downloadTrackLyrics(
						wgctx,
						logger,
						creds.Token,
						creds.CountryCode,
						track.ID,
					)
					if nil != err {
						return types.StoredAlbumTrack{}, fmt.Errorf("download track lyrics: %w", err)
					}

					ext, quality, err := d.downloadTrack(
						wgctx,
						logger,
						creds.Token,
						track.ID,
						trackFs.Path,
					)
					if nil != err {
						return types.StoredAlbumTrack{}, fmt.Errorf("download track: %w", err)
					}

					attrs := TrackEmbeddedAttrs{
						LeadArtist:   track.Artist,
						Album:        album.Title,
						AlbumArtist:  album.Artist,
						Artists:      track.Artists,
						Copyright:    track.Copyright,
						CoverPath:    albumFs.Cover.Path,
						ISRC:         track.ISRC,
						ReleaseDate:  album.ReleaseDate,
						Title:        track.Title,
						TrackNumber:  track.TrackNumber,
						TotalTracks:  album.TotalTracks,
						Version:      track.Version,
						VolumeNumber: track.VolumeNumber,
						TotalVolumes: album.TotalVolumes,
						Credits:      track.Credits,
						Lyrics:       trackLyrics,
						Ext:          ext,
					}
					if err := embedTrackAttributes(
						wgctx,
						logger,
						trackFs.Path,
						attrs,
					); nil != err {
						return types.StoredAlbumTrack{}, fmt.Errorf("embed track attributes: %w", err)
					}

					return types.StoredAlbumTrack{
						Artists:      track.Artists,
						Title:        track.Title,
						TrackNumber:  track.TrackNumber,
						VolumeNumber: track.VolumeNumber,
						Duration:     track.Duration,
						Version:      track.Version,
						CoverID:      album.CoverID,
						Ext:          ext,
						Quality:      quality,
					}, nil
				})
			})
		}
	}

	if err := wg.Wait(); nil != err {
		return fmt.Errorf("wait for track download workers: %w", err)
	}
	if err := ctx.Err(); nil != err {
		return fmt.Errorf("download canceled: %w", err)
	}

	info := types.StoredAlbum{
		Title:          album.Title,
		ReleaseDate:    album.ReleaseDate,
		VolumeTrackIDs: albumVolumeTrackIDs,
	}
	if err := albumFs.InfoFile.Write(info); nil != err {
		logger.Error().Err(err).Msg("Failed to write album info file")
		return fmt.Errorf("write album info file: %v", err)
	}

	return nil
}

func (d *Downloader) fetchAlbumVolumes(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken,
	countryCode string,
	id string,
	totalVolumes int,
) ([][]AlbumTrackMeta, error) {
	if totalVolumes < 0 {
		return nil, fmt.Errorf("invalid number of album volumes: %d", totalVolumes)
	}
	volumes := make([][]AlbumTrackMeta, totalVolumes)
	lastVolume := 1
	query := trackPageQuery{
		token:             accessToken,
		country:           countryCode,
		itemsURL:          fmt.Sprintf(albumItemsCreditsAPIFormat, id),
		rejectCuts:        false,
		shouldReadCredits: true,
	}
	visit := func(track ListTrackMeta, credits TrackCreditsResponse) error {
		volume := track.VolumeNumber
		if volume < lastVolume || volume > totalVolumes {
			return fmt.Errorf("unexpected volume number: %d", volume)
		}
		volumes[volume-1] = append(volumes[volume-1], AlbumTrackMeta{
			Artist:       track.Artist,
			Artists:      track.Artists,
			Duration:     track.Duration,
			ID:           track.ID,
			Title:        track.Title,
			Copyright:    track.Copyright,
			ISRC:         track.ISRC,
			TrackNumber:  track.TrackNumber,
			Version:      track.Version,
			VolumeNumber: track.VolumeNumber,
			Credits:      credits.toTrackCredits(),
		})
		lastVolume = volume

		return nil
	}
	if err := d.walkTrackPages(
		ctx,
		logger,
		query,
		visit,
	); err != nil {
		return nil, err
	}

	return volumes, nil
}

func (d *Downloader) fetchAlbumMeta(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (*types.AlbumMeta, error) {
	cachedAlbumMeta, err := d.cache.AlbumMetadata.Fetch(
		ctx,
		id,
		cache.DefaultAlbumTTL,
		func() (*types.AlbumMeta, error) {
			return d.downloadAlbumMeta(
				ctx,
				logger,
				accessToken,
				countryCode,
				id,
			)
		},
	)
	if nil != err {
		return nil, fmt.Errorf("download album meta: %w", err)
	}

	return cachedAlbumMeta, nil
}

func (d *Downloader) downloadAlbumMeta(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (m *types.AlbumMeta, err error) {
	albumURL, err := url.JoinPath(fmt.Sprintf(albumAPIFormat, id))
	if nil != err {
		logger.Error().Err(err).Msg("Failed to join album base URL with album id")
		return nil, fmt.Errorf("join album base url with album id: %v", err)
	}

	reqURL, err := url.Parse(albumURL)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to parse album URL")
		return nil, fmt.Errorf("parse album url: %v", err)
	}

	params := make(url.Values, 1)
	params.Add("countryCode", countryCode)
	reqURL.RawQuery = params.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get album info request")
		return nil, fmt.Errorf("create get album info request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport: d.transport,
		Timeout:   time.Duration(d.conf.Timeouts.GetAlbumInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get album info request")
		return nil, fmt.Errorf("send get album info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get album info response body")
			err = errors.Join(err, fmt.Errorf("close get album info response body: %v", closeErr))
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

		return nil, fmt.Errorf("unexpected response code %d with body: %s", code, string(respBytes))
	}

	respBytes, err := io.ReadAll(resp.Body)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to read album info 200 response body")
		return nil, fmt.Errorf("read album info 200 response body: %w", err)
	}

	var respBody struct {
		Artist struct {
			Name string `json:"name"`
		} `json:"artist"`
		Title        string `json:"title"`
		ReleaseDate  string `json:"releaseDate"`
		CoverID      string `json:"cover"`
		TotalTracks  int    `json:"numberOfTracks"`
		TotalVolumes int    `json:"numberOfVolumes"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode album info response")
		return nil, fmt.Errorf("decode album info response: %w", err)
	}

	releaseDate, err := time.Parse("2006-01-02", respBody.ReleaseDate)
	if nil != err {
		logger.Error().Err(err).Str("release_date", respBody.ReleaseDate).Msg("Failed to parse album release date")
		return nil, fmt.Errorf("parse album release date: %v", err)
	}

	return &types.AlbumMeta{
		Artist:       respBody.Artist.Name,
		Title:        respBody.Title,
		ReleaseDate:  releaseDate,
		CoverID:      respBody.CoverID,
		TotalTracks:  respBody.TotalTracks,
		TotalVolumes: respBody.TotalVolumes,
	}, nil
}
