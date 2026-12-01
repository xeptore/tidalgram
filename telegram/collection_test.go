package telegram

import (
	"reflect"
	"testing"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/tidal/fs"
	"github.com/xeptore/tidalgram/tidal/types"
)

func TestUploadAlbumNotifiesEachEmptyVolume(t *testing.T) {
	dir := fs.DownloadsDirFrom(t.TempDir())
	album := dir.Album("123")
	if err := album.InfoFile.Write(types.StoredAlbum{VolumeTrackIDs: [][]string{nil, {}}}); err != nil {
		t.Fatal(err)
	}
	var notified []int
	var uploader Uploader
	err := uploader.uploadAlbum(t.Context(), zerolog.Nop(), dir, "123", func(volume int) error {
		notified = append(notified, volume)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(notified, []int{1, 2}) {
		t.Fatalf("notified volumes %v, want [1 2]", notified)
	}
}
