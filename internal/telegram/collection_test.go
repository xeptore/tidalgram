package telegram //nolint:testpackage // Exercises the album helper without a Telegram connection.

import (
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

func TestUploadAlbumNotifiesEachEmptyVolume(t *testing.T) {
	t.Parallel()

	dir := fs.DownloadsDirFrom(t.TempDir())
	album := dir.Album("123")
	stored := types.StoredAlbum{
		Title: "", ReleaseDate: time.Time{}, VolumeTrackIDs: [][]string{nil, {}},
		Artist: "", CoverID: "", TrackCount: 0, Duration: 0,
	}
	if err := album.InfoFile.Write(stored); err != nil {
		t.Fatal(err)
	}
	notified := []int{}
	var uploader Uploader
	err := uploader.uploadAlbum(
		t.Context(),
		zerolog.Nop(),
		dir,
		"123",
		func(volume int) error {
			notified = append(notified, volume)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(notified, []int{1, 2}) {
		t.Fatalf("notified volumes %v, want [1 2]", notified)
	}
}
