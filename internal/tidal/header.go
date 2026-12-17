package tidal

import (
	"context"
	"fmt"

	"github.com/xeptore/tidalgram/internal/tidal/downloader"
	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

// HeaderMetadata describes the original resource after download resolution.
type HeaderMetadata struct {
	Title, Byline              string
	Year, TrackCount, Duration int
}

// DownloadHeader reuses the downloaded resource metadata and any official cover
// already saved for audio delivery. The metadata remains usable if artwork fails.
func (c *Client) DownloadHeader(ctx context.Context, link types.Link) (HeaderMetadata, []byte, error) {
	if err := ctx.Err(); err != nil {
		return HeaderMetadata{}, nil, fmt.Errorf("prepare header: %w", err)
	}
	dir := c.DownloadsDirFs
	switch link.Kind {
	case types.LinkKindTrack:
		file := dir.Track(link.ID)
		info, err := file.InfoFile.Read()
		if err != nil {
			return HeaderMetadata{}, nil, fmt.Errorf("read track header metadata: %w", err)
		}
		meta := HeaderMetadata{
			Title: info.UploadTitle(), Byline: types.JoinArtists(info.Artists),
			Duration: info.Duration, Year: 0, TrackCount: 0,
		}
		if !info.ReleaseDate.IsZero() {
			meta.Year = info.ReleaseDate.Year()
		}

		return headerCover(meta, info.CoverID, file.Cover)
	case types.LinkKindAlbum:
		file := dir.Album(link.ID)
		info, err := file.InfoFile.Read()
		if err != nil {
			return HeaderMetadata{}, nil, fmt.Errorf("read album header metadata: %w", err)
		}
		meta := HeaderMetadata{
			Title: info.Title, Byline: info.Artist, TrackCount: info.TrackCount, Duration: info.Duration, Year: 0,
		}
		if !info.ReleaseDate.IsZero() {
			meta.Year = info.ReleaseDate.Year()
		}

		return headerCover(meta, info.CoverID, file.Cover)
	case types.LinkKindPlaylist:
		info, err := dir.Playlist(link.ID).InfoFile.Read()
		if err != nil {
			return HeaderMetadata{}, nil, fmt.Errorf("read playlist header metadata: %w", err)
		}
		meta := HeaderMetadata{
			Title: info.Title, Byline: info.Creator, TrackCount: info.TrackCount, Duration: info.Duration, Year: 0,
		}
		if info.CoverID == "" {
			return meta, nil, nil
		}
		cover, err := c.dl.PlaylistCover(ctx, info.CoverID)
		if err != nil {
			return meta, nil, fmt.Errorf("get playlist cover: %w", err)
		}

		return meta, cover, nil
	case types.LinkKindMix:
		info, err := dir.Mix(link.ID).InfoFile.Read()
		if err != nil {
			return HeaderMetadata{}, nil, fmt.Errorf("read mix header metadata: %w", err)
		}
		meta := HeaderMetadata{Title: info.Caption, TrackCount: len(info.TrackIDs), Byline: "", Year: 0, Duration: 0}
		if info.CoverURL == "" {
			return meta, nil, nil
		}
		cover, err := c.dl.MixCover(ctx, info.CoverURL)
		if err != nil {
			return meta, nil, fmt.Errorf("get mix cover: %w", err)
		}

		return meta, cover, nil
	case types.LinkKindArtistCredits:
		info, err := dir.ArtistCredits(link.ID).InfoFile.Read()
		if err != nil {
			return HeaderMetadata{}, nil, fmt.Errorf("read artist credits header metadata: %w", err)
		}
		name, cover, err := c.dl.ArtistCreditsHeader(ctx, link.ID)
		meta := HeaderMetadata{
			Title: "Artist credits", Byline: name, TrackCount: len(info.TrackIDs), Year: 0, Duration: 0,
		}

		if err != nil {
			return meta, nil, fmt.Errorf("get artist credits header: %w", err)
		}

		return meta, cover, nil
	case types.LinkKindUnknown, types.LinkKindArtist, types.LinkKindVideo:
	}

	return HeaderMetadata{}, nil, fmt.Errorf("unsupported header resource %s", link.Kind)
}

func headerCover(meta HeaderMetadata, id string, cover fs.Cover) (HeaderMetadata, []byte, error) {
	if id == "" {
		return meta, nil, nil
	}
	data, err := cover.Read()
	if err != nil {
		return meta, nil, fmt.Errorf("read saved cover: %w", err)
	}
	if downloader.IsPlaceholderCover(data) {
		return meta, nil, nil
	}

	return meta, data, nil
}
