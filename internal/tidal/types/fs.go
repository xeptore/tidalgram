package types

import (
	"fmt"
	"time"
)

type StoredMix struct {
	CoverURL string   `json:"cover_url,omitempty"`
	Caption  string   `json:"caption"`
	TrackIDs []string `json:"track_ids"`
}

type StoredArtistCredits struct {
	TrackIDs []string `json:"track_ids"`
}

type Track struct {
	Artists      []TrackArtist `json:"artists"`
	Title        string        `json:"title"`
	Duration     int           `json:"duration"`
	TrackNumber  int           `json:"track_number"`
	VolumeNumber int           `json:"volume_number"`
	Version      *string       `json:"version"`
	CoverID      string        `json:"cover_id"`
	Ext          string        `json:"ext"`
	Quality      string        `json:"quality"`
}

func (t Track) UploadTitle() string {
	title := t.Title
	if nil != t.Version {
		title += " (" + *t.Version + ")"
	}

	return title
}

func (t Track) UploadFilename() string {
	artistName := JoinArtists(t.Artists)
	if nil != t.Version {
		return fmt.Sprintf(
			"%s - %s (%s).%s",
			artistName,
			t.Title,
			*t.Version,
			t.Ext,
		)
	}

	return fmt.Sprintf(
		"%s - %s.%s",
		artistName,
		t.Title,
		t.Ext,
	)
}

type StoredTrack struct {
	Track `json:",inline"`

	AlbumTitle  string    `json:"album_title"`
	ReleaseDate time.Time `json:"release_date"`
}

type StoredAlbumTrack struct {
	Track `json:",inline"`
}

func (t StoredAlbumTrack) UploadFilename() string {
	artistName := JoinArtists(t.Artists)
	if nil != t.Version {
		return fmt.Sprintf(
			"%d. %s - %s (%s).%s",
			t.TrackNumber,
			artistName,
			t.Title,
			*t.Version,
			t.Ext,
		)
	}

	return fmt.Sprintf(
		"%d. %s - %s.%s",
		t.TrackNumber,
		artistName,
		t.Title,
		t.Ext,
	)
}

type StoredPlaylist struct {
	Title      string   `json:"title,omitempty"`
	Creator    string   `json:"creator,omitempty"`
	CoverID    string   `json:"cover_id,omitempty"`
	TrackCount int      `json:"track_count,omitempty"`
	Duration   int      `json:"duration,omitempty"`
	Caption    string   `json:"caption"`
	TrackIDs   []string `json:"track_ids"`
}

type StoredAlbum struct {
	Artist         string     `json:"artist,omitempty"`
	CoverID        string     `json:"cover_id,omitempty"`
	TrackCount     int        `json:"track_count,omitempty"`
	Duration       int        `json:"duration,omitempty"`
	Title          string     `json:"title"`
	ReleaseDate    time.Time  `json:"release_date"`
	VolumeTrackIDs [][]string `json:"volume_track_ids"`
}
