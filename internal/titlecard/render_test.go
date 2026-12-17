package titlecard //nolint:testpackage // Checks internal margin and canvas constants.

import (
	"bytes"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/go-text/typesetting/font"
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
		{
			name: "german", title: "Über die Brücke bei Nacht", byline: "Jürgen Groß & Die schönen Töne",
			details: "TRACK · 2025 · 4:18",
		},
		{
			name:    "norwegian",
			title:   "Blå kveld på Ørsta",
			byline:  "Sæther & Røed", //nolint:misspell // Exercises Norwegian glyphs.
			details: "ALBUM · 2025 · 10 tracks",
		},
		{
			name: "chinese-simplified", title: "雨后的城市", //nolint:gosmopolitan // Exercises Simplified Chinese.
			byline:  "陈晓月", //nolint:gosmopolitan // Exercises Simplified Chinese.
			details: "TRACK · 2025 · 3:42",
		},
		{
			name: "chinese-traditional", title: "雨後的城市", //nolint:gosmopolitan // Exercises Traditional Chinese.
			byline:  "陳曉月", //nolint:gosmopolitan // Exercises Traditional Chinese.
			details: "ALBUM · 2025 · 8 tracks",
		},
		{
			name: "french", title: "L’été à Saint-Étienne", byline: "Maëlle François",
			details: "PLAYLIST · 16 tracks",
		},
		{
			name: "polish", title: "Zażółć gęślą jaźń", byline: "Łukasz Dąbrowski",
			details: "TRACK · 2025 · 3:28",
		},
		{
			name: "vietnamese", title: "Buổi tối ở Đà Nẵng", byline: "Nguyễn Thảo",
			details: "ALBUM · 2025 · 9 tracks",
		},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Parallel()
			fonts, err := loadFonts()
			if err != nil {
				t.Fatal(err)
			}
			checkCardGlyphs(t, fonts.bold, sample.title)
			checkCardGlyphs(t, fonts.regular, sample.byline+" "+sample.details)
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
			compareCardPixels(t, gotImage, wantImage)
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

func compareCardPixels(t *testing.T, got, want image.Image) {
	t.Helper()
	bounds := got.Bounds()
	if bounds != want.Bounds() {
		t.Fatalf("sample bounds = %v, want %v", bounds, want.Bounds())
	}

	// Normalize the PNG decoder's image type so the comparison uses 8-bit channels.
	gotRGBA := image.NewRGBA(bounds)
	draw.Draw(gotRGBA, bounds, got, bounds.Min, draw.Src)
	wantRGBA := image.NewRGBA(bounds)
	draw.Draw(wantRGBA, bounds, want, bounds.Min, draw.Src)
	for i, value := range gotRGBA.Pix {
		expected := wantRGBA.Pix[i]
		delta := int(value) - int(expected)
		// Different CPU rasterization paths can round antialiased RGB channels
		// differently. Allow one 8-bit level and compare alpha exactly.
		if delta < -1 || delta > 1 || (i%4 == 3 && delta != 0) {
			x := bounds.Min.X + i%gotRGBA.Stride/4
			y := bounds.Min.Y + i/gotRGBA.Stride
			t.Fatalf("sample changed at (%d,%d), channel %d: got %d, want %d", x, y, i%4, value, expected)
		}
	}
}

func checkCardGlyphs(t *testing.T, fonts []*font.Font, text string) {
	t.Helper()
	faces := make(fontFaces, 0, len(fonts))
	for _, f := range fonts {
		faces = append(faces, font.NewFace(f))
	}
	for _, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		if _, ok := faces.ResolveFace(r).NominalGlyph(r); !ok {
			t.Errorf("no bundled glyph for %U in %q", r, text)
		}
	}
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
