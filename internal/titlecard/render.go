package titlecard

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"strings"
	"sync"

	"github.com/go-text/typesetting/di"
	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
	"golang.org/x/text/unicode/bidi"
)

const (
	size           = 1280
	padding        = 80
	maxBlockHeight = 760
)

//go:embed fonts/*.ttf fonts/*.otf
var fontFiles embed.FS

type fontSet struct {
	regular, bold []*font.Font
}

var loadFonts = sync.OnceValues(func() (fontSet, error) {
	var fonts fontSet
	entries, err := fontFiles.ReadDir("fonts")
	if err != nil {
		return fonts, fmt.Errorf("list title card fonts: %w", err)
	}
	for _, entry := range entries {
		data, err := fontFiles.ReadFile("fonts/" + entry.Name())
		if err != nil {
			return fonts, fmt.Errorf("read title card font: %w", err)
		}
		face, err := font.ParseTTF(bytes.NewReader(data))
		if err != nil {
			return fonts, fmt.Errorf("parse %s: %w", entry.Name(), err)
		}
		switch {
		case entry.Name() == "NunitoSans-VF.ttf":
			fonts.regular = append([]*font.Font{face.Font}, fonts.regular...)
			fonts.bold = append([]*font.Font{face.Font}, fonts.bold...)
		case strings.HasSuffix(entry.Name(), "-Bold.ttf"):
			fonts.bold = append(fonts.bold, face.Font)
		case strings.HasSuffix(entry.Name(), "-Regular.ttf"):
			fonts.regular = append(fonts.regular, face.Font)
		default:
			fonts.regular = append(fonts.regular, face.Font)
			fonts.bold = append(fonts.bold, face.Font)
		}
	}

	return fonts, nil
})

type fontFaces []*font.Face

func (faces fontFaces) ResolveFace(r rune) *font.Face {
	for _, face := range faces {
		if _, ok := face.NominalGlyph(r); ok {
			return face
		}
	}

	return faces[0]
}

type line struct {
	runs        shaping.Line
	minX, maxX  fixed.Int26_6
	top, bottom fixed.Int26_6
	gap         int
	shade       color.Color
}

type layout struct {
	shaper        shaping.HarfbuzzShaper
	segmenter     shaping.Segmenter
	wrapper       shaping.LineWrapper
	regular, bold fontFaces
}

// Render draws the title, optional byline and resource details as a PNG.
func Render(ctx context.Context, title, byline, details string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("render title card: %w", err)
	}
	fonts, err := loadFonts()
	if err != nil {
		return nil, err
	}
	var l layout
	// Shaping and outline extraction populate per-face caches.
	for _, f := range fonts.regular {
		l.regular = append(l.regular, font.NewFace(f))
	}
	for _, f := range fonts.bold {
		face := font.NewFace(f)
		face.SetVariations([]font.Variation{{Tag: opentype.MustNewTag("wght"), Value: 600}})
		l.bold = append(l.bold, face)
	}
	for scale := 100; scale >= 40; scale -= 10 {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("render title card: %w", err)
		}
		titleLines, bylineLines, detailLines := 32, 32, 32
		if scale == 40 {
			titleLines, bylineLines, detailLines = 10, 4, 2
		}
		lines, titleTruncated := l.wrap(title, l.bold, 88*scale/100, titleLines, color.White)
		secondary := color.Gray{Y: 224}
		byline, bylineTruncated := l.wrap(byline, l.regular, 48*scale/100, bylineLines, secondary)
		details, detailsTruncated := l.wrap(details, l.regular, 32*scale/100, detailLines, secondary)
		if scale > 40 && (titleTruncated || bylineTruncated || detailsTruncated) {
			continue
		}
		lines = append(lines, byline...)
		lines = append(lines, details...)
		if len(lines) > 0 && fits(lines) {
			return rasterize(ctx, lines)
		}
	}

	return nil, errors.New("title card text does not fit")
}

func (l *layout) wrap(text string, faces fontFaces, px, limit int, shade color.Color) ([]line, bool) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return nil, false
	}
	runes := []rune(text)
	direction := paragraphDirection(runes)
	input := shaping.Input{ //nolint:exhaustruct_v5 // Segmenter supplies face, script and language.
		Text: runes, RunEnd: len(runes), Direction: direction, Size: fixed.I(px),
	}
	runs := make([]shaping.Output, 0, 4)
	for _, segment := range l.segmenter.Split(input, faces) {
		runs = append(runs, l.shaper.Shape(segment))
	}
	mark := shaping.Input{ //nolint:exhaustruct_v5 // Ellipsis uses default language and font features.
		Text: []rune{'…'}, RunEnd: 1, Face: faces.ResolveFace('…'), Size: fixed.I(px), Direction: direction,
	}
	config := shaping.WrapConfig{
		Direction: direction, TruncateAfterLines: limit, Truncator: l.shaper.Shape(mark),
		TextContinues: false, BreakPolicy: shaping.WhenNecessary, DisableTrailingWhitespaceTrim: false,
	}
	wrapped, truncated := l.wrapper.WrapParagraph(config, size-2*padding-12, runes, shaping.NewSliceIterator(runs))
	lines := make([]line, 0, len(wrapped))
	for i, runs := range wrapped {
		runs = slices.Clone(runs)
		slices.SortFunc(runs, func(a, b shaping.Output) int {
			return int(a.VisualIndex - b.VisualIndex)
		})
		var ln line
		ln.runs = runs
		ln.shade = shade
		ln.gap = max(8, px/6)
		if i == 0 {
			ln.gap = 22
		}
		ln.measure()
		lines = append(lines, ln)
	}

	return lines, truncated > 0
}

func paragraphDirection(runes []rune) di.Direction {
	for _, r := range runes {
		prop, _ := bidi.LookupRune(r)
		class := prop.Class()
		if class == bidi.R || class == bidi.AL {
			return di.DirectionRTL
		}
		if class == bidi.L {
			return di.DirectionLTR
		}
	}

	return di.DirectionLTR
}

func (l *line) measure() {
	var x fixed.Int26_6
	for _, run := range l.runs {
		for _, glyph := range run.Glyphs {
			if glyph.Width != 0 && glyph.Height != 0 {
				left := x + glyph.XOffset + glyph.XBearing
				top := -glyph.YOffset - glyph.YBearing
				l.minX = min(l.minX, left)
				l.maxX = max(l.maxX, left+glyph.Width)
				l.top = min(l.top, top)
				l.bottom = max(l.bottom, top-glyph.Height)
			}
			x += glyph.Advance
		}
	}
}

func fits(lines []line) bool {
	var height int
	for i, ln := range lines {
		if (ln.maxX - ln.minX).Ceil() > size-2*padding {
			return false
		}
		height += ln.bottom.Ceil() - ln.top.Floor()
		if i != 0 {
			height += ln.gap
		}
	}

	return height <= maxBlockHeight
}

func rasterize(ctx context.Context, lines []line) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	var origin image.Point
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Black), origin, draw.Src)
	bottom := size - padding
	for _, ln := range slices.Backward(lines) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("render title card: %w", err)
		}
		top := bottom - (ln.bottom.Ceil() - ln.top.Floor())
		if top != bottom {
			mask := vector.NewRasterizer(size, bottom-top)
			x := fixed.I(size-padding-1) - ln.maxX
			baseline := float32(-ln.top.Floor())
			for _, run := range ln.runs {
				scale := float32(run.Size) / (64 * float32(run.Face.Upem()))
				for _, glyph := range run.Glyphs {
					outline, ok := run.Face.GlyphData(glyph.GlyphID).(font.GlyphOutline)
					if ok {
						gx := float32(x+glyph.XOffset) / 64
						gy := baseline - float32(glyph.YOffset)/64
						traceGlyph(mask, outline, scale, gx, gy)
					}
					x += glyph.Advance
				}
			}
			mask.Draw(img, image.Rect(0, top, size, bottom), image.NewUniform(ln.shade), origin)
		}
		bottom = top - ln.gap
	}
	var output bytes.Buffer
	if err := png.Encode(&output, img); err != nil {
		return nil, fmt.Errorf("encode title card: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("finish title card: %w", err)
	}

	return output.Bytes(), nil
}

func traceGlyph(mask *vector.Rasterizer, glyph font.GlyphOutline, scale, x, y float32) {
	for _, segment := range glyph.Segments {
		a, b, c := segment.Args[0], segment.Args[1], segment.Args[2]
		switch segment.Op {
		case opentype.SegmentOpMoveTo:
			mask.ClosePath()
			mask.MoveTo(x+a.X*scale, y-a.Y*scale)
		case opentype.SegmentOpLineTo:
			mask.LineTo(x+a.X*scale, y-a.Y*scale)
		case opentype.SegmentOpQuadTo:
			mask.QuadTo(x+a.X*scale, y-a.Y*scale, x+b.X*scale, y-b.Y*scale)
		case opentype.SegmentOpCubeTo:
			mask.CubeTo(x+a.X*scale, y-a.Y*scale, x+b.X*scale, y-b.Y*scale, x+c.X*scale, y-c.Y*scale)
		}
	}
	mask.ClosePath()
}
