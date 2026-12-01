package downloader

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const pageItemTypeTrack = "track"

type trackPage struct {
	Total int `json:"totalNumberOfItems"`
	Items []struct {
		Type    string         `json:"type"`
		Cut     any            `json:"any"`
		Credits jsontext.Value `json:"credits"`
		Item    struct {
			ID           int    `json:"id"`
			StreamReady  bool   `json:"streamReady"`
			TrackNumber  int    `json:"trackNumber"`
			VolumeNumber int    `json:"volumeNumber"`
			Title        string `json:"title"`
			ISRC         string `json:"isrc"`
			Copyright    string `json:"copyright"`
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

type trackPageQuery struct {
	token             string
	country           string
	itemsURL          string
	rejectCuts        bool
	shouldReadCredits bool
}

func (d *Downloader) walkTrackPages(
	ctx context.Context,
	logger zerolog.Logger,
	query trackPageQuery,
	visit func(ListTrackMeta, TrackCreditsResponse) error,
) error {
	for offset := 0; ; {
		body, err := d.fetchListPagedItems(
			ctx,
			logger,
			query.token,
			query.country,
			query.itemsURL,
			offset,
		)
		if err != nil {
			return fmt.Errorf("fetch tracks at offset %d: %w", offset, err)
		}
		var page trackPage
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("decode tracks at offset %d: %w", offset, err)
		}

		for _, entry := range page.Items {
			item := entry.Item
			if entry.Type != pageItemTypeTrack || !item.StreamReady {
				continue
			}
			if query.rejectCuts && entry.Cut != nil {
				return errors.New("cut items are not supported")
			}
			artists := make([]types.TrackArtist, len(item.Artists))
			for i, artist := range item.Artists {
				switch artist.Type {
				case types.ArtistTypeMain, types.ArtistTypeFeatured:
					artists[i] = types.TrackArtist{Name: artist.Name, Type: artist.Type}
				default:
					return fmt.Errorf("unexpected track artist type: %s", artist.Type)
				}
			}
			track := ListTrackMeta{
				AlbumID:      strconv.Itoa(item.Album.ID),
				AlbumTitle:   item.Album.Title,
				ISRC:         item.ISRC,
				Copyright:    item.Copyright,
				Artist:       item.Artist.Name,
				Artists:      artists,
				CoverID:      item.Album.Cover,
				Duration:     item.Duration,
				ID:           strconv.Itoa(item.ID),
				Title:        item.Title,
				TrackNumber:  item.TrackNumber,
				Version:      item.Version,
				VolumeNumber: item.VolumeNumber,
			}
			var credits TrackCreditsResponse
			if len(entry.Credits) != 0 && query.shouldReadCredits {
				if err := json.Unmarshal(entry.Credits, &credits); err != nil {
					return fmt.Errorf("decode track credits: %w", err)
				}
			}
			if err := visit(track, credits); err != nil {
				return err
			}
		}

		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return nil
		}
	}
}
