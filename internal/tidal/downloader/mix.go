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

func (d *Downloader) mix(
	ctx context.Context,
	logger zerolog.Logger,
	id string,
	onStart func(string) error,
) error {
	creds := d.auth.Credentials()
	mix, err := d.fetchMixMeta(
		ctx,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get mix meta: %w", err)
	}
	if err := onStart(mix.Title); err != nil {
		return fmt.Errorf("report download start: %w", err)
	}

	tracks, err := d.fetchMixTracks(
		ctx,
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

	info := types.StoredMix{
		CoverURL: mix.CoverURL,
		Caption:  mix.Title,
		TrackIDs: lo.Map(tracks, func(t ListTrackMeta, _ int) string { return t.ID }),
	}
	if err := mixFs.InfoFile.Write(info); nil != err {
		return fmt.Errorf("write mix info: %w", err)
	}

	return nil
}

func (d *Downloader) fetchMixMeta(
	ctx context.Context,
	accessToken string,
	countryCode string,
	id string,
) (m *MixMeta, err error) {
	mixInfoURL := "https://tidal.com/v1/pages/mix"
	reqURL, err := url.Parse(mixInfoURL)
	if nil != err {
		return nil, fmt.Errorf("parse mix info url: %w", err)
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
		return nil, fmt.Errorf("create get mix info request: %w", err)
	}

	req.Header.Add("Authorization", "Bearer "+accessToken)
	req.Header.Add(
		"User-Agent",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:132.0) Gecko/20100101 Firefox/132.0",
	)
	req.Header.Add("Accept", "application/json")

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetMixInfo) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, fmt.Errorf("send get mix info request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get mix info response body: %w", closeErr))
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
		return nil, fmt.Errorf("read 200 response body: %w", err)
	}

	var body struct {
		mixMetadata

		Rows []struct {
			Modules []struct {
				Mix *mixMetadata `json:"mix"`
			} `json:"modules"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(respBytes, &body); err != nil {
		return nil, fmt.Errorf("decode mix info response: %w", err)
	}

	meta := body.mixMetadata
	for _, row := range body.Rows {
		for _, module := range row.Modules {
			mix := module.Mix
			if mix == nil || (mix.ID != "" && mix.ID != id) {
				continue
			}
			if mix.Title != "" {
				meta.Title = mix.Title
			}
			if cover := mix.coverURL(); cover != "" {
				return &MixMeta{Title: meta.Title, CoverURL: cover}, nil
			}
		}
	}
	if meta.Title == "" {
		return nil, errors.New("mix info response has no title")
	}

	return &MixMeta{Title: meta.Title, CoverURL: meta.coverURL()}, nil
}

type mixMetadata struct {
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	Images    map[string]mixImage `json:"images"`
	MixImages []mixImage          `json:"mixImages"`
}

func (m mixMetadata) coverURL() string {
	// Some page responses only supply a URL for LARGE. The header checks
	// the downloaded image dimensions before sending it to Telegram.
	large := m.Images["LARGE"]
	if large.Width == 0 && large.Height == 0 && validCoverURL(large.URL) {
		return large.URL
	}

	var cover mixImage
	for _, image := range m.Images {
		cover = largerSquareMixImage(cover, image)
	}
	for _, image := range m.MixImages {
		cover = largerSquareMixImage(cover, image)
	}

	return cover.URL
}

type MixMeta struct {
	Title    string
	CoverURL string
}

type mixImage struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func largerSquareMixImage(current, candidate mixImage) mixImage {
	if validCoverURL(candidate.URL) && candidate.Width == candidate.Height && candidate.Width > 0 {
		if candidate.Width > current.Width || (candidate.Width == current.Width && candidate.URL < current.URL) {
			return candidate
		}
	}

	return current
}

func (d *Downloader) fetchMixTracks(
	ctx context.Context,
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
		query,
		visit,
	); err != nil {
		return nil, err
	}

	return tracks, nil
}
