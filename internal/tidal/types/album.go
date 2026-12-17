package types

import (
	"time"
)

type AlbumMeta struct {
	Artist       string
	ArtistNames  string
	Duration     int
	Title        string
	ReleaseDate  time.Time
	CoverID      string
	TotalTracks  int
	TotalVolumes int
}
