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

func (d *Downloader) mix(ctx context.Context, logger zerolog.Logger, id string) error {
	creds := d.auth.Credentials()
	mix, err := d.fetchMixMeta(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get mix meta: %w", err)
	}

	tracks, err := d.fetchMixTracks(
		ctx,
		logger,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get mix tracks: %w", err)
	}

	var (
		mixFs     = d.dir.Mix(id)
		wg, wgctx = errgroup.WithContext(ctx)
	)

	wg.SetLimit(max(1, d.conf.Concurrency.MixTracks))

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

			trackFs := mixFs.Track(track.ID)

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

	info := types.StoredMix{
		Caption:  mix.Title,
		TrackIDs: lo.Map(tracks, func(t ListTrackMeta, _ int) string { return t.ID }),
	}
	if err := mixFs.InfoFile.Write(info); nil != err {
		logger.Error().Err(err).Msg("Failed to write mix info")
		return fmt.Errorf("write mix info: %v", err)
	}

	return nil
}

func (d *Downloader) fetchMixMeta(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	countryCode string,
	id string,
) (m *MixMeta, err error) {
	mixInfoURL := "https://tidal.com/v1/pages/mix"
	reqURL, err := url.Parse(mixInfoURL)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to parse mix info URL")
		return nil, fmt.Errorf("parse mix info url: %v", err)
	}

	reqParams := make(url.Values, 4)
	reqParams.Add("mixId", id)
	reqParams.Add("countryCode", countryCode)
	reqParams.Add("locale", "en_US")
	reqParams.Add("deviceType", "BROWSER")
	reqURL.RawQuery = reqParams.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to create get mix info request")
		return nil, fmt.Errorf("create get mix info request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)
	req.Header.Add(
		"User-Agent",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:132.0) Gecko/20100101 Firefox/132.0",
	)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport: d.transport,
		Timeout:   time.Duration(d.conf.Timeouts.GetMixInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		logger.Error().Err(err).Msg("Failed to send get mix info request")
		return nil, fmt.Errorf("send get mix info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			logger.Error().Err(closeErr).Msg("Failed to close get mix info response body")
			err = errors.Join(err, fmt.Errorf("close get mix info response body: %v", closeErr))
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
		logger.Error().Err(err).Msg("Failed to read 200 response body")
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var body struct {
		Title *string `json:"title"`
	}
	if err := json.Unmarshal(respBytes, &body); nil != err {
		logger.Error().Err(err).Bytes("response_body", respBytes).Msg("Invalid mix info response json")
		return nil, fmt.Errorf("decode mix info response: %w", err)
	}
	if nil == body.Title {
		logger.Error().Bytes("response_body", respBytes).Msg("Unexpected mix info response")
		return nil, fmt.Errorf("unexpected mix info response: %s", string(respBytes))
	}

	return &MixMeta{Title: *body.Title}, nil
}

type MixMeta struct {
	Title string
}

func (d *Downloader) fetchMixTracks(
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
		itemsURL:          fmt.Sprintf(mixItemsAPIFormat, id),
		rejectCuts:        false,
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
