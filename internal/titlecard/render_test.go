package titlecard //nolint:testpackage // Checks internal margin and canvas constants.

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTitleCardSamples(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct {
		name, title, byline, details string
	}{
		{name: "track", title: "شب، سکوت، کویر", byline: "محمدرضا شجریان", details: "TRACK · 2000 · 6:24"},
		{
			name: "album", title: "A Long Way Home Through Cities That Never Sleep",
			byline: "Maya Chen, The Northern Lights Quartet", details: "ALBUM · 2025 · 12 tracks",
		},
		{
			name:   "playlist",
			title:  "深夜のレコード棚", //nolint:gosmopolitan // Exercises Japanese glyphs.
			byline: "Radio Tidalgram", details: "PLAYLIST · 32 tracks",
		},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Parallel()
			got, err := Render(t.Context(), sample.title, sample.byline, sample.details)
			if err != nil {
				t.Fatal(err)
			}
			checkCardBounds(t, got)
			path := filepath.Join("testdata", sample.name+".png")
			if os.Getenv("UPDATE_TITLE_CARD_SAMPLES") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// Compare pixels so a PNG encoder update does not invalidate the samples.
			gotImage, err := png.Decode(bytes.NewReader(got))
			if err != nil {
				t.Fatal(err)
			}
			wantImage, err := png.Decode(bytes.NewReader(want))
			if err != nil {
				t.Fatal(err)
			}
			for y := range size {
				for x := range size {
					if gotImage.At(x, y) != wantImage.At(x, y) {
						t.Fatalf("sample changed at (%d,%d)", x, y)
					}
				}
			}
		})
	}
}

func TestTitleCardFitsLongUnicodeMetadata(t *testing.T) {
	t.Parallel()
	title := strings.Repeat("महासंगीतAntidisestablishmentarianismالعربية ", 80)
	byline := strings.Repeat("ศิลปิน · オーケストラ · אמן ", 20)
	details := "PLAYLIST · 82 tracks"
	got, err := Render(t.Context(), title, byline, details)
	if err != nil {
		t.Fatal(err)
	}
	checkCardBounds(t, got)
	again, err := Render(t.Context(), title, byline, details)
	if err != nil || !bytes.Equal(got, again) {
		t.Fatalf("render is not deterministic: %v", err)
	}
	changed, err := Render(t.Context(), title, "", "PLAYLIST")
	if err != nil || bytes.Equal(got, changed) {
		t.Fatalf("missing optional metadata did not change image: %v", err)
	}
	checkCardBounds(t, changed)
}

func checkCardBounds(t *testing.T, data []byte) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 1280, 1280) {
		t.Fatalf("image size = %v", img.Bounds())
	}
	right, bottom := -1, -1
	for y := range size {
		for x := range size {
			if r, g, b, a := img.At(x, y).RGBA(); r|g|b == 0 && a == 0xffff {
				continue
			}
			if x < padding || x >= size-padding || y < size-padding-maxBlockHeight || y >= size-padding {
				t.Fatalf("text exceeds margins at (%d,%d)", x, y)
			}
			right = max(right, x)
			bottom = max(bottom, y)
		}
	}
	if right < size-padding-2 || bottom < size-padding-2 {
		t.Fatalf("text fails to anchor to bottom-right (right=%d, bottom=%d)", right, bottom)
	}
}
