package downloader

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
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

func (d *Downloader) playlist(
	ctx context.Context,
	logger zerolog.Logger,
	id string,
	onStart func(string) error,
) error {
	creds := d.auth.Credentials()
	playlist, err := d.fetchPlaylistMeta(
		ctx,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get playlist meta: %w", err)
	}
	if err := onStart(playlist.Title); err != nil {
		return fmt.Errorf("report download start: %w", err)
	}

	tracks, err := d.fetchPlaylistTracks(
		ctx,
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
				return fmt.Errorf("check if track cover exists: %w", statErr)
			}

			if !exists {
				coverBytes, err := d.fetchCover(
					wgctx,
					track.CoverID,
				)
				if nil != err {
					return fmt.Errorf("get track cover: %w", err)
				}
				if err := trackFs.Cover.Write(coverBytes); nil != err {
					return fmt.Errorf("write track cover: %w", err)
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
					creds.Token,
					track.ID,
				)
				if nil != err {
					return types.StoredTrack{}, fmt.Errorf("get track credits: %w", err)
				}

				trackLyrics, err := d.downloadTrackLyrics(
					wgctx,
					creds.Token,
					creds.CountryCode,
					track.ID,
				)
				if nil != err {
					return types.StoredTrack{}, fmt.Errorf("download track lyrics: %w", err)
				}

				album, err := d.fetchAlbumMeta(
					wgctx,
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
		Title:      playlist.Title,
		Creator:    playlist.Creator,
		CoverID:    playlist.CoverID,
		TrackCount: playlist.TrackCount,
		Duration:   playlist.Duration,
		Caption: fmt.Sprintf(
			"%s (%d - %d)",
			playlist.Title,
			playlist.StartYear,
			playlist.EndYear,
		),
		TrackIDs: lo.Map(tracks, func(t ListTrackMeta, _ int) string { return t.ID }),
	}
	if err := playlistFs.InfoFile.Write(info); nil != err {
		return fmt.Errorf("write playlist info file: %w", err)
	}

	return nil
}

func (d *Downloader) fetchPlaylistMeta(
	ctx context.Context,
	accessToken string,
	countryCode string,
	id string,
) (m *PlaylistMeta, err error) {
	playlistURL, err := url.JoinPath(fmt.Sprintf(playlistAPIFormat, id))
	if nil != err {
		return nil, fmt.Errorf("join playlist base url with playlist id: %w", err)
	}

	reqURL, err := url.Parse(playlistURL)
	if nil != err {
		return nil, fmt.Errorf("parse playlist url: %w", err)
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
		return nil, fmt.Errorf("create get playlist info request: %w", err)
	}

	req.Header.Add("Accept", "application/json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetPlaylistInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send get playlist info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get playlist info response body: %w", closeErr))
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
		return nil, fmt.Errorf("unexpected status code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		Title      string `json:"title"`
		CoverID    string `json:"squareImage"`
		TrackCount int    `json:"numberOfTracks"`
		Duration   int    `json:"duration"`
		Creator    struct {
			Name string `json:"name"`
		} `json:"creator"`
		Created     string `json:"created"`
		LastUpdated string `json:"lastUpdated"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, fmt.Errorf("decode 200 response body: %w", err)
	}

	const dateLayout = "2006-01-02T15:04:05.000-0700"
	createdAt, err := time.Parse(dateLayout, respBody.Created)
	if nil != err {
		return nil, fmt.Errorf("parse playlist created date: %w", err)
	}

	lastUpdatedAt, err := time.Parse(dateLayout, respBody.LastUpdated)
	if nil != err {
		return nil, fmt.Errorf("parse playlist last updated date: %w", err)
	}

	return &PlaylistMeta{
		Title:      respBody.Title,
		CoverID:    respBody.CoverID,
		TrackCount: respBody.TrackCount,
		Duration:   respBody.Duration,
		Creator:    respBody.Creator.Name,
		StartYear:  createdAt.Year(),
		EndYear:    lastUpdatedAt.Year(),
	}, nil
}

type PlaylistMeta struct {
	Creator    string
	CoverID    string
	TrackCount int
	Duration   int
	Title      string
	StartYear  int
	EndYear    int
}

func (d *Downloader) fetchPlaylistTracks(
	ctx context.Context,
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
		query,
		visit,
	); err != nil {
		return nil, err
	}

	return tracks, nil
}
