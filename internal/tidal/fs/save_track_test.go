package fs_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xeptore/tidalgram/internal/tidal/fs"
)

func TestSaveTrackRecoversIncompleteDownload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	audio := filepath.Join(dir, "audio")
	info := fs.InfoFile[string]{Path: filepath.Join(dir, "audio.json")}
	if err := os.WriteFile(audio, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := info.Write("stale"); err != nil {
		t.Fatal(err)
	}

	interrupted := errors.New("interrupted")
	err := fs.SaveTrack(audio, info, func() (string, error) {
		if _, err := os.Stat(info.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale metadata is still present: %v", err)
		}
		if err := os.WriteFile(audio, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		return "", interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("got %v, want the download error", err)
	}
	if _, err := os.Stat(audio); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial audio remains: %v", err)
	}

	// Simulate artifacts left by a process that exited before running cleanup.
	if err := os.WriteFile(audio, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(info.Path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = fs.SaveTrack(audio, info, func() (string, error) {
		return "fresh", os.WriteFile(audio, []byte("complete"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := info.Read()
	if err != nil || *got != "fresh" {
		t.Fatalf("got %v, %v", got, err)
	}
	if err := fs.SaveTrack(audio, info, func() (string, error) {
		t.Fatal("complete download should be reused")
		return "", nil
	}); err != nil {
		t.Fatal(err)
	}
}
