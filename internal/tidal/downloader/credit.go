package downloader

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	iofs "io/fs"
	"net/url"
	"strconv"
	"strings"

	"github.com/rs/zerolog"
	"github.com/samber/lo"
	"golang.org/x/sync/errgroup"

	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const countryCodeParam = "countryCode"

// ArtistCreditsHeader retrieves the artist's name and official square image for a credits request.
func (d *Downloader) ArtistCreditsHeader(ctx context.Context, id string) (string, []byte, error) {
	if !types.ValidMediaID(id) {
		return "", nil, errors.New("invalid TIDAL artist ID")
	}
	creds := d.auth.Credentials()
	query := url.Values{countryCodeParam: {creds.CountryCode}}
	endpoint := "https://api.tidal.com/v1/artists/" + id + "?" + query.Encode()
	data, err := d.httpGet(ctx, creds.Token, endpoint)
	if err != nil {
		return "", nil, fmt.Errorf("get credits artist: %w", err)
	}
	var artist struct {
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}
	if err := json.Unmarshal(data, &artist); err != nil {
		return "", nil, fmt.Errorf("decode credits artist: %w", err)
	}
	if artist.Picture == "" {
		return artist.Name, nil, nil
	}

	cover, err := d.sizedCover(ctx, artist.Picture, 750)

	return artist.Name, cover, err
}

func (d *Downloader) artistCredits(
	ctx context.Context,
	logger zerolog.Logger,
	id string,
	onStart func(string) error,
) error {
	creds := d.auth.Credentials()

	tracks, err := d.fetchArtistCreditsTracks(
		ctx,
		creds.Token,
		creds.CountryCode,
		id,
	)
	if nil != err {
		return fmt.Errorf("get artist credits tracks: %w", err)
	}
	if err := onStart(""); err != nil {
		return fmt.Errorf("report download start: %w", err)
	}

	var (
		creditsFs = d.dir.ArtistCredits(id)
		wg, wgctx = errgroup.WithContext(ctx)
	)

	wg.SetLimit(max(1, d.conf.Concurrency.ArtistCreditsTracks))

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

			trackFs := creditsFs.Track(track.ID)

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

	info := types.StoredArtistCredits{
		TrackIDs: lo.Map(tracks, func(t ListTrackMeta, _ int) string { return t.ID }),
	}
	if err := creditsFs.InfoFile.Write(info); nil != err {
		return fmt.Errorf("write artist credits info: %w", err)
	}

	return nil
}

func (d *Downloader) fetchArtistCreditsTracks(
	ctx context.Context,
	accessToken string,
	countryCode string,
	id string,
) ([]ListTrackMeta, error) {
	var tracks []ListTrackMeta

	pagePath, err := d.fetchArtistCreditsPagePath(
		ctx,
		accessToken,
		countryCode,
		id,
	)
	if nil != err {
		return nil, fmt.Errorf("get artist credits page path: %w", err)
	}
	if pagePath == "" {
		return nil, errors.New("artist credits page path is empty")
	}

	for i := 0; ; i++ {
		pageTracks, rem, err := d.artistCreditsTracksPage(
			ctx,
			accessToken,
			countryCode,
			pagePath,
			id,
			i,
		)
		if nil != err {
			return nil, fmt.Errorf("get artist credits tracks page: %w", err)
		}

		if len(tracks) == 0 {
			tracks = pageTracks
		} else {
			tracks = append(tracks, pageTracks...)
		}

		if rem == 0 {
			break
		}
	}

	return tracks, nil
}

func (d *Downloader) fetchArtistCreditsPagePath(
	ctx context.Context,
	accessToken,
	countryCode,
	id string,
) (string, error) {
	reqURL, err := url.Parse("https://tidal.com/v1/pages/contributor")
	if nil != err {
		return "", fmt.Errorf("parse artist credits page url: %w", err)
	}
	queryParams := url.Values{
		"artistId":       []string{id},
		countryCodeParam: []string{countryCode},
		"deviceType":     []string{"BROWSER"},
		"locale":         []string{"en_US"},
	}
	reqURL.RawQuery = queryParams.Encode()

	respBytes, err := d.httpGet(
		ctx,
		accessToken,
		reqURL.String(),
	)
	if nil != err {
		return "", fmt.Errorf("get artist credits page: %w", err)
	}

	var body struct {
		Rows []struct {
			Modules []struct {
				PagedList struct {
					DataAPIPath jsontext.Value `json:"dataApiPath"`
				} `json:"pagedList"`
			} `json:"modules"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(respBytes, &body); nil != err {
		return "", fmt.Errorf("decode artist credits page response: %w", err)
	}
	if len(body.Rows) < 2 || len(body.Rows[1].Modules) == 0 {
		return "", errors.New("artist credits page response does not contain data api path")
	}

	value := body.Rows[1].Modules[0].PagedList.DataAPIPath
	if len(value) == 0 {
		return "", errors.New("artist credits page response does not contain data api path")
	}
	if value.Kind() != '"' {
		return "", errors.New("unexpected artist credits page response: data api path is not a string")
	}
	var path string
	if err := json.Unmarshal(value, &path); nil != err {
		return "", fmt.Errorf("decode artist credits page data api path: %w", err)
	}

	parsedPath, err := url.Parse(path)
	if nil != err {
		return "", fmt.Errorf("parse artist credits page data api path: %w", err)
	}

	return parsedPath.Path, nil
}

func (d *Downloader) artistCreditsTracksPage(
	ctx context.Context,
	accessToken string,
	countryCode string,
	pagePath string,
	id string,
	page int,
) (ts []ListTrackMeta, rem int, err error) {
	// dataApiPath comes from the remote page. Keep its decoded segments under /v1.
	relativePath := strings.TrimPrefix(pagePath, "/")
	if !iofs.ValidPath(relativePath) || relativePath == "." || strings.ContainsAny(relativePath, "\\%") {
		return nil, 0, errors.New("invalid artist credits tracks page path")
	}

	artistCreditsURL := url.URL{ //nolint:exhaustruct_v5
		Scheme: httpsScheme,
		Host:   "api.tidal.com",
		Path:   "/v1/" + relativePath,
	}
	queryParams := url.Values{
		"artistId":       []string{id},
		"offset":         []string{strconv.Itoa(page * artistCreditsPageSize)},
		"limit":          []string{strconv.Itoa(artistCreditsPageSize)},
		countryCodeParam: []string{countryCode},
		"deviceType":     []string{"BROWSER"},
		"locale":         []string{"en_US"},
	}
	artistCreditsURL.RawQuery = queryParams.Encode()

	respBytes, err := d.httpGet(
		ctx,
		accessToken,
		artistCreditsURL.String(),
	)
	if nil != err {
		return nil, 0, fmt.Errorf("get artist credits tracks page: %w", err)
	}

	var respBody struct {
		TotalNumberOfItems int `json:"totalNumberOfItems"`
		Items              []struct {
			Type string `json:"type"`
			Item struct {
				ID           int    `json:"id"`
				StreamReady  bool   `json:"streamReady"`
				TrackNumber  int    `json:"trackNumber"`
				VolumeNumber int    `json:"volumeNumber"`
				Title        string `json:"title"`
				Copyright    string `json:"copyright"`
				ISRC         string `json:"isrc"`
				Duration     int    `json:"duration"`
				Artist       struct {
					Name string `json:"name"`
				} `json:"artist"`
				Artists []struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"artists"`
				Album struct {
					ID    int    `json:"id"`
					Cover string `json:"cover"`
					Title string `json:"title"`
				} `json:"album"`
				Version *string `json:"version"`
			} `json:"item"`
		} `json:"items"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, 0, fmt.Errorf("decode artist credits tracks page response: %w", err)
	}

	thisPageItemsCount := len(respBody.Items)
	if thisPageItemsCount == 0 {
		return nil, 0, nil
	}

	for _, v := range respBody.Items {
		if v.Type != pageItemTypeTrack || !v.Item.StreamReady {
			continue
		}

		if ts == nil {
			ts = make([]ListTrackMeta, 0, thisPageItemsCount)
		}

		artists := make([]types.TrackArtist, len(v.Item.Artists))
		for i, a := range v.Item.Artists {
			switch a.Type {
			case types.ArtistTypeMain, types.ArtistTypeFeatured:
			default:
				return nil, 0, fmt.Errorf("unexpected artist credits artist type: %s", a.Type)
			}
			artists[i] = types.TrackArtist{Name: a.Name, Type: a.Type}
		}

		t := ListTrackMeta{
			AlbumID:      strconv.Itoa(v.Item.Album.ID),
			AlbumTitle:   v.Item.Album.Title,
			ISRC:         v.Item.ISRC,
			Copyright:    v.Item.Copyright,
			Artist:       v.Item.Artist.Name,
			Artists:      artists,
			CoverID:      v.Item.Album.Cover,
			Duration:     v.Item.Duration,
			ID:           strconv.Itoa(v.Item.ID),
			Title:        v.Item.Title,
			TrackNumber:  v.Item.TrackNumber,
			Version:      v.Item.Version,
			VolumeNumber: v.Item.VolumeNumber,
		}
		ts = append(ts, t)
	}

	rem = max(respBody.TotalNumberOfItems-(thisPageItemsCount+page*artistCreditsPageSize), 0)

	return ts, rem, nil
}
