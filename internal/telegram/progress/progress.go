package progress

import (
	"context"
	"math"
	"sync/atomic"

	"github.com/gotd/td/telegram/uploader"
)

type Monitor interface {
	Percent() int
}

type BatchMonitor struct {
	tracks []BatchTrack
}

func NewBatchMonitor(size int) *BatchMonitor {
	return &BatchMonitor{
		tracks: make([]BatchTrack, size),
	}
}

func (p *BatchMonitor) Set(i int, t *Track, c *Cover) {
	p.tracks[i] = BatchTrack{
		cover: c,
		track: t,
	}
}

func (p *BatchMonitor) At(i int) (*Track, *Cover) {
	f := p.tracks[i]
	return f.track, f.cover
}

func (p *BatchMonitor) Percent() int {
	var uploaded, total int64
	for _, f := range p.tracks {
		if f.cover != nil {
			total += f.cover.Size
			uploaded += f.cover.uploaded.Load()
		}
		if f.track != nil {
			total += f.track.Size
			uploaded += f.track.uploaded.Load()
		}
	}

	return percent(uploaded, total)
}

type BatchTrack struct {
	cover *Cover
	track *Track
}

type AlbumMonitor struct {
	tracks []AlbumTrack
}

func NewAlbumMonitor(size int) *AlbumMonitor {
	return &AlbumMonitor{
		tracks: make([]AlbumTrack, size),
	}
}

func (p *AlbumMonitor) Set(i int, t *Track) {
	p.tracks[i] = AlbumTrack{
		track: t,
	}
}

func (p *AlbumMonitor) At(i int) *Track {
	return p.tracks[i].track
}

func (p *AlbumMonitor) Percent() int {
	var uploaded, total int64
	for _, f := range p.tracks {
		if f.track != nil {
			total += f.track.Size
			uploaded += f.track.uploaded.Load()
		}
	}

	return percent(uploaded, total)
}

type AlbumTrack struct {
	track *Track
}

type TrackMonitor struct {
	total int64
	cover *Cover
	track *Track
}

func NewTrackMonitor(cover *Cover, track *Track) *TrackMonitor {
	return &TrackMonitor{
		total: cover.Size + track.Size,
		cover: cover,
		track: track,
	}
}

func (p *TrackMonitor) Percent() int {
	if p.total <= 0 {
		return 0
	}

	uploaded := p.cover.uploaded.Load() + p.track.uploaded.Load()

	return percent(uploaded, p.total)
}

type CoverMonitor struct {
	total int64
	cover *Cover
}

func NewCoverMonitor(cover *Cover) *CoverMonitor {
	return &CoverMonitor{
		total: cover.Size,
		cover: cover,
	}
}

func (p *CoverMonitor) Percent() int {
	if p.total <= 0 {
		return 0
	}

	uploaded := p.cover.uploaded.Load()

	return percent(uploaded, p.total)
}

func percent(uploaded, total int64) int {
	if total <= 0 {
		return 0
	}

	return int(math.Floor(float64(min(uploaded, total)) / float64(total) * 100))
}

type Cover struct {
	Size     int64
	uploaded atomic.Int64
}

func (c *Cover) Chunk(ctx context.Context, state uploader.ProgressState) error {
	advance(&c.uploaded, state.Uploaded)
	return nil
}

// Finish marks the cover fully uploaded. Cached album items use this so the
// progress monitor does not wait on bytes that will not be sent.
func (c *Cover) Finish() {
	c.uploaded.Store(c.Size)
}

type Track struct {
	Size     int64
	uploaded atomic.Int64
}

func (t *Track) Chunk(ctx context.Context, state uploader.ProgressState) error {
	advance(&t.uploaded, state.Uploaded)
	return nil
}

// Finish marks the track fully uploaded. Cached album items use this so the
// progress monitor does not wait on bytes that will not be sent.
func (t *Track) Finish() {
	t.uploaded.Store(t.Size)
}

// Upload callbacks from different workers can arrive out of order.
func advance(uploaded *atomic.Int64, next int64) {
	for current := uploaded.Load(); next > current; current = uploaded.Load() {
		if uploaded.CompareAndSwap(current, next) {
			return
		}
	}
}
