package fs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xeptore/tidalgram/internal/tidal/fs"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

func TestAuthFileJSON(t *testing.T) {
	t.Parallel()

	file := fs.AuthFile(filepath.Join(t.TempDir(), "auth.json"))
	legacy := `{"token":"access","refresh_token":"refresh","expires_at":123,"country_code":"DE"}`
	if err := os.WriteFile(string(file), []byte(legacy+"\n"), 0o600); nil != err {
		t.Fatal(err)
	}
	want := fs.AuthFileContent{Token: "access", RefreshToken: "refresh", ExpiresAt: 123, CountryCode: "DE"}
	got, err := file.Read()
	if nil != err || nil == got || *got != want {
		t.Fatalf("read legacy auth file: got %+v, %v", got, err)
	}

	for _, test := range []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"token":"access","unexpected":true}`},
		{name: "duplicate field", body: `{"token":"first","token":"second"}`},
		{name: "trailing value", body: legacy + " {}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			file := fs.AuthFile(filepath.Join(t.TempDir(), "auth.json"))
			if err := os.WriteFile(string(file), []byte(test.body), 0o600); nil != err {
				t.Fatal(err)
			}
			if _, err := file.Read(); nil == err {
				t.Fatal("expected invalid auth file to be rejected")
			}
		})
	}
}

func TestInfoFileJSON(t *testing.T) {
	t.Parallel()

	file := fs.InfoFile[types.StoredAlbumTrack]{Path: filepath.Join(t.TempDir(), "track.json")}
	legacy := `{"artists":null,"title":"Track","duration":180,"track_number":1,"volume_number":1,` +
		`"version":null,"cover_id":"cover","ext":"flac","quality":"LOSSLESS"}`
	if err := os.WriteFile(file.Path, []byte(legacy+"\n"), 0o600); nil != err {
		t.Fatal(err)
	}
	track, err := file.Read()
	if nil != err {
		t.Fatal(err)
	}
	if track.Title != "Track" || track.TrackNumber != 1 || nil != track.Artists {
		t.Fatalf("unexpected legacy track: %+v", track)
	}
	if err := file.Write(*track); nil != err {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file.Path)
	if nil != err {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"artists":null`) || !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("unexpected track encoding: %s", data)
	}
}
