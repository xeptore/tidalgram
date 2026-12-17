package downloader

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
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

func (d *Downloader) album(
	ctx context.Context,
	logger zerolog.Logger,
	id string,
	onStart func(string) error,
) error {
	logger.Debug().Msg("Downloading album")

	creds := d.auth.Credentials()
	album, err := d.fetchAlbumMeta(
		ctx,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get album meta: %w", err)
	}
	if err := onStart(album.Title); err != nil {
		return fmt.Errorf("report download start: %w", err)
	}

	volumes, err := d.fetchAlbumVolumes(
		ctx,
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
			return fmt.Errorf("check if track cover file exists: %w", statErr)
		}

		if !exists {
			coverBytes, err := d.fetchCover(
				ctx,
				album.CoverID,
			)
			if nil != err {
				return fmt.Errorf("get album cover: %w", err)
			}
			if err := albumFs.Cover.Write(coverBytes); nil != err {
				return fmt.Errorf("write album cover: %w", err)
			}
		}
	}

	var trackCount int
	for _, volTracks := range volumes {
		trackCount += len(volTracks)
		for _, track := range volTracks {
			d.cache.TrackCredits.Set(track.ID, &track.Credits, cache.DefaultTrackCreditsTTL)
		}
	}

	var (
		albumVolumeTrackIDs = mathutil.MakeAlbumShape[AlbumTrackMeta, string](volumes)
		wg, wgctx           = errgroup.WithContext(ctx)
	)

	wg.SetLimit(max(1, d.conf.Concurrency.AlbumTracks))

	seen := make(map[string]struct{}, trackCount)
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
		Artist:         album.ArtistNames,
		CoverID:        album.CoverID,
		TrackCount:     album.TotalTracks,
		Duration:       album.Duration,
		Title:          album.Title,
		ReleaseDate:    album.ReleaseDate,
		VolumeTrackIDs: albumVolumeTrackIDs,
	}
	if err := albumFs.InfoFile.Write(info); nil != err {
		return fmt.Errorf("write album info file: %w", err)
	}

	return nil
}

func (d *Downloader) fetchAlbumVolumes(
	ctx context.Context,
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
		query,
		visit,
	); err != nil {
		return nil, err
	}

	return volumes, nil
}

func (d *Downloader) fetchAlbumMeta(
	ctx context.Context,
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
	accessToken string,
	countryCode string,
	id string,
) (m *types.AlbumMeta, err error) {
	albumURL, err := url.JoinPath(fmt.Sprintf(albumAPIFormat, id))
	if nil != err {
		return nil, fmt.Errorf("join album base url with album id: %w", err)
	}

	reqURL, err := url.Parse(albumURL)
	if nil != err {
		return nil, fmt.Errorf("parse album url: %w", err)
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
		return nil, fmt.Errorf("create get album info request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetAlbumInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send get album info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get album info response body: %w", closeErr))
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
		return nil, fmt.Errorf("read album info 200 response body: %w", err)
	}

	var respBody struct {
		Artist struct {
			Name string `json:"name"`
		} `json:"artist"`
		Artists      []types.TrackArtist `json:"artists"`
		Duration     int                 `json:"duration"`
		Title        string              `json:"title"`
		ReleaseDate  string              `json:"releaseDate"`
		CoverID      string              `json:"cover"`
		TotalTracks  int                 `json:"numberOfTracks"`
		TotalVolumes int                 `json:"numberOfVolumes"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, fmt.Errorf("decode album info response: %w", err)
	}

	releaseDate, err := time.Parse("2006-01-02", respBody.ReleaseDate)
	if nil != err {
		return nil, fmt.Errorf("parse album release date: %w", err)
	}

	artistNames := types.JoinArtists(respBody.Artists)
	if artistNames == "" {
		artistNames = respBody.Artist.Name
	}

	return &types.AlbumMeta{
		Artist:       respBody.Artist.Name,
		ArtistNames:  artistNames,
		Duration:     respBody.Duration,
		Title:        respBody.Title,
		ReleaseDate:  releaseDate,
		CoverID:      respBody.CoverID,
		TotalTracks:  respBody.TotalTracks,
		TotalVolumes: respBody.TotalVolumes,
	}, nil
}
