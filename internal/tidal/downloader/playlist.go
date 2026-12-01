package downloader

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog"
	"github.com/samber/lo"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

func (d *Downloader) playlist(ctx context.Context, logger zerolog.Logger, id string) error {
	creds := d.auth.Credentials()
	playlist, err := d.fetchPlaylistMeta(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get playlist meta: %w", err)
	}

	tracks, err := d.fetchPlaylistTracks(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get playlist tracks: %w", err)
	}

	var (
		playlistFs = d.dir.Playlist(id)
		wg, wgctx  = errgroup.WithContext(ctx)
	)

	wg.SetLimit(max(1, d.conf.Concurrency.PlaylistTracks))

	seen := make(map[string]struct{}, len(tracks))
	for i, track := range tracks {
		if _, exists := seen[track.ID]; exists {
			continue
		}
		seen[track.ID] = struct{}{}

		if nil != wgctx.Err() {
			break
		}

		wg.Go(func() (err error) {
			if err := wgctx.Err(); nil != err {
				return fmt.Errorf("start download worker: %w", err)
			}

			logger := logger.With().Int("track_index", i).Str("track_id", track.ID).Logger()

			trackFs := playlistFs.Track(track.ID)

			exists, statErr := trackFs.Cover.IsDownloaded()
			if nil != statErr {
				logger.Error().Err(statErr).Msg("Failed to check if track cover exists")
				return fmt.Errorf("check if track cover exists: %v", statErr)
			}

			if !exists {
				coverBytes, err := d.fetchCover(
					wgctx,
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

			return fs.SaveTrack(trackFs.Path, trackFs.InfoFile, func() (types.StoredTrack, error) {
				ext, quality, err := d.downloadTrack(
					wgctx,
					logger,
					creds.Token,
					track.ID,
					trackFs.Path,
				)
				if nil != err {
					return types.StoredTrack{}, fmt.Errorf("download track: %w", err)
				}

				trackCredits, err := d.fetchTrackCredits(
					wgctx,
					logger,
					creds.Token,
					track.ID,
				)
				if nil != err {
					return types.StoredTrack{}, fmt.Errorf("get track credits: %w", err)
				}

				trackLyrics, err := d.downloadTrackLyrics(
					wgctx,
					logger,
					creds.Token,
					creds.CountryCode,
					track.ID,
				)
				if nil != err {
					return types.StoredTrack{}, fmt.Errorf("download track lyrics: %w", err)
				}

				album, err := d.fetchAlbumMeta(
					wgctx,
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
					wgctx,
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
		})
	}

	if err := wg.Wait(); nil != err {
		return fmt.Errorf("wait for track download workers: %w", err)
	}
	if err := ctx.Err(); nil != err {
		return fmt.Errorf("download canceled: %w", err)
	}

	info := types.StoredPlaylist{
		Caption: fmt.Sprintf(
			"%s (%d - %d)",
			playlist.Title,
			playlist.StartYear,
			playlist.EndYear,
		),
		TrackIDs: lo.Map(tracks, func(t ListTrackMeta, _ int) string { return t.ID }),
	}
	if err := playlistFs.InfoFile.Write(info); nil != err {
		logger.Error().Err(err).Msg("Failed to write playlist info file")
		return fmt.Errorf("write playlist info file: %v", err)
	}

	return nil
}

func (d *Downloader) fetchPlaylistMeta(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (m *PlaylistMeta, err error) {
	playlistURL, err := url.JoinPath(fmt.Sprintf(playlistAPIFormat, id))
	if nil != err {
		logger.Error().Err(err).Msg("Failed to join playlist base URL with playlist id")
		return nil, fmt.Errorf("join playlist base url with playlist id: %v", err)
	}

	reqURL, err := url.Parse(playlistURL)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to parse playlist URL")
		return nil, fmt.Errorf("parse playlist url: %v", err)
	}

	queryParams := make(url.Values, 1)
	queryParams.Add("countryCode", countryCode)
	reqURL.RawQuery = queryParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get playlist info request")
		return nil, fmt.Errorf("create get playlist info request: %w", err)
	}

	req.Header.Add("Accept", "application/json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport: d.transport,
		Timeout:   time.Duration(d.conf.Timeouts.GetPlaylistInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get playlist info request")
		return nil, fmt.Errorf("send get playlist info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get playlist info response body")
			err = errors.Join(err, fmt.Errorf("close get playlist info response body: %v", closeErr))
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
		Title       string `json:"title"`
		Created     string `json:"created"`
		LastUpdated string `json:"lastUpdated"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Failed to decode 200 response body")
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	const dateLayout = "2006-01-02T15:04:05.000-0700"
	createdAt, err := time.Parse(dateLayout, respBody.Created)
	if nil != err {
		logger.Error().Err(err).Str("created", respBody.Created).Msg("Failed to parse playlist created date")
		return nil, fmt.Errorf("parse playlist created date: %v", err)
	}

	lastUpdatedAt, err := time.Parse(dateLayout, respBody.LastUpdated)
	if nil != err {
		logger.Error().Err(err).Str("last_updated", respBody.LastUpdated).Msg("Failed to parse playlist last updated date")
		return nil, fmt.Errorf("parse playlist last updated date: %v", err)
	}

	return &PlaylistMeta{
		Title:     respBody.Title,
		StartYear: createdAt.Year(),
		EndYear:   lastUpdatedAt.Year(),
	}, nil
}

type PlaylistMeta struct {
	Title     string
	StartYear int
	EndYear   int
}

func (d *Downloader) fetchPlaylistTracks(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) ([]ListTrackMeta, error) {
	var tracks []ListTrackMeta
	query := trackPageQuery{
		token:             accessToken,
		country:           countryCode,
		itemsURL:          fmt.Sprintf(playlistItemsAPIFormat, id),
		rejectCuts:        true,
		shouldReadCredits: false,
	}
	visit := func(track ListTrackMeta, _ TrackCreditsResponse) error {
		tracks = append(tracks, track)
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

	return tracks, nil
}
