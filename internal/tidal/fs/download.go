package fs

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type DownloadsDir string

func DownloadsDirFrom(d string) DownloadsDir {
	return DownloadsDir(d)
}

func (d DownloadsDir) Album(id string) Album {
	dirPath := d.path()

	return Album{
		DirPath:  dirPath,
		InfoFile: InfoFile[types.StoredAlbum]{Path: filepath.Join(dirPath, id+".json")},
		Cover:    Cover{Path: filepath.Join(dirPath, id+".jpg")},
	}
}

type Album struct {
	DirPath  string
	InfoFile InfoFile[types.StoredAlbum]
	Cover    Cover
}

func (a Album) Track(vol int, id string) AlbumTrack {
	trackPath := filepath.Join(a.DirPath, id)

	return AlbumTrack{
		Path:     trackPath,
		InfoFile: InfoFile[types.StoredAlbumTrack]{Path: trackPath + ".json"},
	}
}

type AlbumTrack struct {
	Path     string
	InfoFile InfoFile[types.StoredAlbumTrack]
}

func (d DownloadsDir) Track(id string) Track {
	trackPath := filepath.Join(d.path(), id)

	return Track{
		Path:     trackPath,
		InfoFile: InfoFile[types.StoredTrack]{Path: trackPath + ".json"},
		Cover:    Cover{Path: trackPath + ".jpg"},
	}
}

func (d DownloadsDir) Playlist(id string) Playlist {
	dirPath := d.path()

	return Playlist{
		DirPath:  dirPath,
		InfoFile: InfoFile[types.StoredPlaylist]{Path: filepath.Join(dirPath, id+".json")},
	}
}

type Playlist struct {
	DirPath  string
	InfoFile InfoFile[types.StoredPlaylist]
}

func (p Playlist) Track(id string) Track {
	trackPath := filepath.Join(p.DirPath, id)

	return Track{
		Path:     trackPath,
		InfoFile: InfoFile[types.StoredTrack]{Path: trackPath + ".json"},
		Cover:    Cover{Path: trackPath + ".jpg"},
	}
}

func (d DownloadsDir) Mix(id string) Mix {
	dirPath := d.path()

	return Mix{
		DirPath:  dirPath,
		InfoFile: InfoFile[types.StoredMix]{Path: filepath.Join(dirPath, id+".json")},
	}
}

type Mix struct {
	DirPath  string
	InfoFile InfoFile[types.StoredMix]
}

func (m Mix) Track(id string) Track {
	trackPath := filepath.Join(m.DirPath, id)

	return Track{
		Path:     trackPath,
		InfoFile: InfoFile[types.StoredTrack]{Path: trackPath + ".json"},
		Cover:    Cover{Path: trackPath + ".jpg"},
	}
}

type ArtistCredits struct {
	DirPath  string
	InfoFile InfoFile[types.StoredArtistCredits]
}

func (d DownloadsDir) ArtistCredits(id string) ArtistCredits {
	dirPath := d.path()

	return ArtistCredits{
		DirPath:  dirPath,
		InfoFile: InfoFile[types.StoredArtistCredits]{Path: filepath.Join(dirPath, id+".json")},
	}
}

func (d DownloadsDir) path() string {
	return string(d)
}

func (a ArtistCredits) Track(id string) Track {
	trackPath := filepath.Join(a.DirPath, id)

	return Track{
		Path:     trackPath,
		InfoFile: InfoFile[types.StoredTrack]{Path: trackPath + ".json"},
		Cover:    Cover{Path: trackPath + ".jpg"},
	}
}

type Cover struct {
	Path string
}

func (c Cover) IsDownloaded() (bool, error) {
	return fileExists(c.Path)
}

func fileExists(path string) (bool, error) {
	if _, err := os.Lstat(path); nil != err {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("stat file: %v", err)
	}

	return true, nil
}

func (c Cover) Write(b []byte) (err error) {
	f, err := os.OpenFile(c.Path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_SYNC, 0o600)
	if nil != err {
		return fmt.Errorf("open cover file for write: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close cover file: %w", closeErr))
		}
		if nil != err {
			if removeErr := os.Remove(c.Path); nil != removeErr {
				if !errors.Is(removeErr, os.ErrNotExist) {
					err = errors.Join(err, fmt.Errorf("remove cover file: %v", removeErr))
				}
			}
		}
	}()

	if _, err := f.Write(b); nil != err {
		return fmt.Errorf("write cover file: %v", err)
	}

	if err := f.Sync(); nil != err {
		return fmt.Errorf("sync cover file: %v", err)
	}

	return nil
}

func (c Cover) Read() ([]byte, error) {
	b, err := os.ReadFile(c.Path)
	if nil != err {
		return nil, fmt.Errorf("read cover file: %v", err)
	}

	return b, nil
}

type Track struct {
	Path     string
	InfoFile InfoFile[types.StoredTrack]
	Cover    Cover
}

// SaveTrack rebuilds incomplete downloads and publishes metadata after the audio is ready.
func SaveTrack[T any](path string, info InfoFile[T], download func() (T, error)) (err error) {
	stat, err := os.Lstat(path)
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("stat track audio: %w", err)
	case err == nil && !stat.Mode().IsRegular():
		return fmt.Errorf("track audio %q is not a regular file", path)
	case err == nil && stat.Size() > 0:
		if _, err := info.Read(); err == nil {
			return nil
		}
	}

	// A stale sidecar must not make newly created, partial audio look complete.
	if err := os.Remove(info.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale track info: %w", err)
	}

	defer func() {
		if err != nil {
			if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("remove incomplete track audio: %w", removeErr))
			}
		}
	}()
	metadata, err := download()
	if err != nil {
		return err
	}
	stat, err = os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat downloaded track audio: %w", err)
	}
	if !stat.Mode().IsRegular() || stat.Size() == 0 {
		return fmt.Errorf("downloaded track audio %q must be a nonempty regular file", path)
	}
	if err := info.Write(metadata); err != nil {
		return fmt.Errorf("write track info: %w", err)
	}

	return nil
}

type InfoFile[T any] struct {
	Path string
}

func (p InfoFile[T]) Read() (*T, error) {
	return readInfoFile(p)
}

func readInfoFile[T any](file InfoFile[T]) (t *T, err error) {
	filePath := file.Path

	f, err := os.OpenFile(filePath, os.O_RDONLY, 0o0600)
	if nil != err {
		return nil, fmt.Errorf("open info file for read: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close info file: %v", closeErr))
		}
	}()

	var out T
	if err := json.UnmarshalRead(f, &out); nil != err {
		return nil, fmt.Errorf("decode info file contents: %v", err)
	}

	return &out, nil
}

func (p InfoFile[T]) Write(v T) error {
	return writeInfoFile(p, v)
}

func writeInfoFile[T any](file InfoFile[T], obj T) (err error) {
	filePath := file.Path

	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o0600)
	if nil != err {
		return fmt.Errorf("open info file for write: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close info file: %w", closeErr))
		}
		if nil != err {
			if removeErr := os.Remove(filePath); nil != removeErr {
				if !errors.Is(removeErr, os.ErrNotExist) {
					err = errors.Join(err, fmt.Errorf("remove info file: %v", removeErr))
				}
			}
		}
	}()

	if err := json.MarshalEncode(jsontext.NewEncoder(f), obj, json.FormatNilSliceAsNull(true)); nil != err {
		return fmt.Errorf("write info content: %v", err)
	}

	if err := f.Sync(); nil != err {
		return fmt.Errorf("sync info file: %v", err)
	}

	return nil
}
