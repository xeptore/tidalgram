package cache

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/karlseguin/ccache/v3"

	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const (
	DefaultDownloadedCoverTTL = 1 * time.Hour
	DefaultAlbumTTL           = 1 * time.Hour
	DefaultUploadedCoverTTL   = 1 * time.Hour
	DefaultTrackCreditsTTL    = 1 * time.Hour
)

type Cache struct {
	AlbumMetadata AlbumMetadata
	Covers        DownloadedCovers
	TrackCredits  TrackCredits
	stop          func()
}

func New() *Cache {
	albumsMetaCache := ccache.New(
		ccache.Configure[*types.AlbumMeta]().
			MaxSize(1000).
			GetsPerPromote(3).
			PercentToPrune(10),
	)

	downloadedCoversCache := ccache.New(
		ccache.Configure[[]byte]().
			MaxSize(100).
			GetsPerPromote(3).
			PercentToPrune(10),
	)

	trackCreditsCache := ccache.New(
		ccache.Configure[*types.TrackCredits]().
			MaxSize(10_000).
			GetsPerPromote(3).
			PercentToPrune(10),
	)

	return &Cache{
		stop: sync.OnceFunc(func() {
			albumsMetaCache.Stop()
			downloadedCoversCache.Stop()
			trackCreditsCache.Stop()
		}),
		AlbumMetadata: AlbumMetadata{
			entries: albumsMetaCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
		Covers: DownloadedCovers{
			entries: downloadedCoversCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
		TrackCredits: TrackCredits{
			entries: trackCreditsCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
	}
}

type DownloadedCovers struct {
	entries *ccache.Cache[[]byte]
	pending pendingFetches
}

func (c *DownloadedCovers) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() ([]byte, error),
) ([]byte, error) {
	v, err := fetchCached(
		ctx,
		c.entries,
		&c.pending,
		k,
		ttl,
		fetch,
		bytes.Clone,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch cover: %w", err)
	}

	return v, nil
}

type AlbumMetadata struct {
	entries *ccache.Cache[*types.AlbumMeta]
	pending pendingFetches
}

func (c *AlbumMetadata) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() (*types.AlbumMeta, error),
) (*types.AlbumMeta, error) {
	v, err := fetchCached(
		ctx,
		c.entries,
		&c.pending,
		k,
		ttl,
		fetch,
		cloneAlbumMeta,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch album meta: %w", err)
	}

	return v, nil
}

type TrackCredits struct {
	entries *ccache.Cache[*types.TrackCredits]
	pending pendingFetches
}

func (c *TrackCredits) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() (*types.TrackCredits, error),
) (*types.TrackCredits, error) {
	v, err := fetchCached(
		ctx,
		c.entries,
		&c.pending,
		k,
		ttl,
		fetch,
		cloneTrackCredits,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch track credits: %w", err)
	}

	return v, nil
}

func (c *TrackCredits) Set(k string, v *types.TrackCredits, ttl time.Duration) {
	c.entries.Set(k, cloneTrackCredits(v), ttl)
}

// Close stops the cache workers. Call it after all cache use has finished.
func (c *Cache) Close() {
	if c.stop != nil {
		c.stop()
	}
}

type pendingFetches struct {
	mu   sync.Mutex
	keys map[string]chan struct{}
}

func fetchCached[T any](
	ctx context.Context,
	entries *ccache.Cache[T],
	pending *pendingFetches,
	key string,
	ttl time.Duration,
	fetch func() (T, error),
	clone func(T) T,
) (T, error) {
	var zero T
	var done chan struct{}
	for {
		if err := ctx.Err(); nil != err {
			return zero, fmt.Errorf("fetch canceled: %w", err)
		}
		if item := entries.Get(key); nil != item && !item.Expired() {
			return clone(item.Value()), nil
		}

		pending.mu.Lock()
		inFlight, exists := pending.keys[key]
		if !exists {
			done = make(chan struct{})
			pending.keys[key] = done
			pending.mu.Unlock()

			break
		}
		pending.mu.Unlock()

		select {
		case <-ctx.Done():
			return zero, fmt.Errorf("wait for cache entry: %w", ctx.Err())
		case <-inFlight:
		}
	}

	defer func() {
		pending.mu.Lock()
		delete(pending.keys, key)
		close(done)
		pending.mu.Unlock()
	}()

	item, err := entries.Fetch(key, ttl, func() (T, error) {
		value, err := fetch()
		if err != nil {
			return zero, err
		}

		return clone(value), nil
	})
	if nil != err {
		return zero, fmt.Errorf("load cache entry: %w", err)
	}

	return clone(item.Value()), nil
}

func cloneAlbumMeta(meta *types.AlbumMeta) *types.AlbumMeta {
	if meta == nil {
		return nil
	}

	return new(*meta)
}

func cloneTrackCredits(credits *types.TrackCredits) *types.TrackCredits {
	if credits == nil {
		return nil
	}

	return &types.TrackCredits{
		Producers:           slices.Clone(credits.Producers),
		Composers:           slices.Clone(credits.Composers),
		Lyricists:           slices.Clone(credits.Lyricists),
		AdditionalProducers: slices.Clone(credits.AdditionalProducers),
		Engineers:           slices.Clone(credits.Engineers),
		Arrangers:           slices.Clone(credits.Arrangers),
		Publishers:          slices.Clone(credits.Publishers),
	}
}
