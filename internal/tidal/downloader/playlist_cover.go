package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/xeptore/tidalgram/internal/cache"
	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

// PlaylistCover prefers the API's square artwork. Some playlists only expose
// their cover on the public share page, which publishes the exact CDN URL.
func (d *Downloader) PlaylistCover(ctx context.Context, id, coverID string) ([]byte, error) {
	if !types.ValidMediaID(id) {
		return nil, errors.New("invalid TIDAL playlist ID")
	}

	key := "playlist:" + id + ":" + coverID
	data, err := d.cache.Covers.Fetch(ctx, key, cache.DefaultDownloadedCoverTTL, func() ([]byte, error) {
		if types.ValidMediaID(coverID) {
			cover, err := d.downloadCoverSize(ctx, coverID, 1080)
			if err == nil {
				return cover, nil
			}
			if ctx.Err() != nil || errors.Is(err, ErrTooManyRequests) {
				return nil, err
			}
		}

		address, err := d.playlistImageURL(ctx, id)
		if err != nil {
			return nil, err
		}

		return d.downloadCoverURL(ctx, address)
	})
	if err != nil {
		return nil, fmt.Errorf("fetch playlist artwork: %w", err)
	}

	return data, nil
}

func (d *Downloader) playlistImageURL(ctx context.Context, id string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://tidal.com/playlist/"+id, nil)
	if err != nil {
		return "", fmt.Errorf("create playlist page request: %w", err)
	}
	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.DownloadCover) * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request playlist page: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("playlist page returned status %d", resp.StatusCode)
	}

	// Only inspect the head of the public page. Never send API credentials
	// to the share page or follow image URLs outside the TIDAL CDN.
	tokens := html.NewTokenizer(io.LimitReader(resp.Body, 1<<20))
	for {
		switch tokens.Next() {
		case html.TextToken, html.CommentToken, html.DoctypeToken:
			continue
		case html.ErrorToken:
			if !errors.Is(tokens.Err(), io.EOF) {
				return "", fmt.Errorf("read playlist page: %w", tokens.Err())
			}

			return "", errCoverNotFound
		case html.EndTagToken:
			if name, _ := tokens.TagName(); string(name) == "head" {
				return "", errCoverNotFound
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokens.Token()
			if token.Data != "meta" {
				continue
			}
			var property, address string
			for _, attr := range token.Attr {
				switch attr.Key {
				case "property":
					property = attr.Val
				case "content":
					address = attr.Val
				}
			}
			if property == "og:image" && validCoverURL(address) &&
				strings.HasPrefix(address, "https://resources.tidal.com/images/") {
				return address, nil
			}
		}
	}
}
