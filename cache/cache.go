package cache

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/karlseguin/ccache/v3"

	"github.com/xeptore/tidalgram/tidal/types"
)

const (
	DefaultDownloadedCoverTTL = 1 * time.Hour
	DefaultAlbumTTL           = 1 * time.Hour
	DefaultUploadedCoverTTL   = 1 * time.Hour
	DefaultTrackCreditsTTL    = 1 * time.Hour
)

type Cache struct {
	AlbumsMeta   AlbumsMetaCache
	Covers       DownloadedCoversCache
	TrackCredits TrackCreditsCache
	stop         func()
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
		AlbumsMeta: AlbumsMetaCache{
			c: albumsMetaCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
		Covers: DownloadedCoversCache{
			c: downloadedCoversCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
		TrackCredits: TrackCreditsCache{
			c: trackCreditsCache,
			pending: pendingFetches{
				mu:   sync.Mutex{},
				keys: make(map[string]chan struct{}),
			},
		},
	}
}

type DownloadedCoversCache struct {
	c       *ccache.Cache[[]byte]
	pending pendingFetches
}

func (dcc *DownloadedCoversCache) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() ([]byte, error),
) (*ccache.Item[[]byte], error) {
	v, err := fetchCached(
		ctx,
		dcc.c,
		&dcc.pending,
		k,
		ttl,
		fetch,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch cover: %w", err)
	}

	return v, nil
}

type AlbumsMetaCache struct {
	c       *ccache.Cache[*types.AlbumMeta]
	pending pendingFetches
}

func (amc *AlbumsMetaCache) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() (*types.AlbumMeta, error),
) (*ccache.Item[*types.AlbumMeta], error) {
	v, err := fetchCached(
		ctx,
		amc.c,
		&amc.pending,
		k,
		ttl,
		fetch,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch album meta: %w", err)
	}

	return v, nil
}

type TrackCreditsCache struct {
	c       *ccache.Cache[*types.TrackCredits]
	pending pendingFetches
}

func (tcc *TrackCreditsCache) Fetch(
	ctx context.Context,
	k string,
	ttl time.Duration,
	fetch func() (*types.TrackCredits, error),
) (*ccache.Item[*types.TrackCredits], error) {
	v, err := fetchCached(
		ctx,
		tcc.c,
		&tcc.pending,
		k,
		ttl,
		fetch,
	)
	if nil != err {
		return nil, fmt.Errorf("fetch track credits: %w", err)
	}

	return v, nil
}

func (tcc *TrackCreditsCache) Set(k string, v *types.TrackCredits, ttl time.Duration) {
	tcc.c.Set(k, v, ttl)
}

// Close stops the cache workers. Call it after all cache use has finished.
func (c *Cache) Close() {
	c.stop()
}

type pendingFetches struct {
	mu   sync.Mutex
	keys map[string]chan struct{}
}

func fetchCached[T any](
	ctx context.Context,
	c *ccache.Cache[T],
	pending *pendingFetches,
	key string,
	ttl time.Duration,
	fetch func() (T, error),
) (*ccache.Item[T], error) {
	var done chan struct{}
	for {
		if err := ctx.Err(); nil != err {
			return nil, fmt.Errorf("fetch canceled: %w", err)
		}
		if item := c.Get(key); nil != item && !item.Expired() {
			return item, nil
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
			return nil, fmt.Errorf("wait for cache entry: %w", ctx.Err())
		case <-inFlight:
		}
	}

	defer func() {
		pending.mu.Lock()
		delete(pending.keys, key)
		close(done)
		pending.mu.Unlock()
	}()

	item, err := c.Fetch(key, ttl, fetch)
	if nil != err {
		return nil, fmt.Errorf("load cache entry: %w", err)
	}

	return item, nil
}
