package downloader

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/httputil"
	"github.com/xeptore/tidalgram/internal/tidal/auth"
	"github.com/xeptore/tidalgram/internal/tidal/mpd"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type Stream interface {
	saveTo(
		ctx context.Context,
		logger zerolog.Logger,
		transport http.RoundTripper,
		accessToken string,
		fileName string,
	) error
}

func (d *Downloader) fetchStream(
	ctx context.Context,
	logger zerolog.Logger,
	accessToken string,
	id string,
) (s Stream, ext string, quality string, err error) {
	trackURL := fmt.Sprintf(trackStreamAPIFormat, id)
	reqURL, err := url.Parse(trackURL)
	if nil != err {
		return nil, "", "", fmt.Errorf("parse track url to build track stream urls: %w", err)
	}

	params := make(url.Values, 5)
	params.Add("adaptive", "false")
	params.Add("formats", "HEAACV1")
	params.Add("formats", "AACLC")
	params.Add("formats", "FLAC")
	params.Add("formats", "FLAC_HIRES")
	params.Add("manifestType", "MPEG_DASH")
	params.Add("uriScheme", "DATA")
	params.Add("usage", "PLAYBACK")

	reqURL.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		reqURL.String(),
		nil,
	)
	if nil != err {
		return nil, "", "", fmt.Errorf("create get track stream urls request: %w", err)
	}

	req.Header.Add("Accept", "application/vnd.api+json")
	req.Header.Add("Authorization", "Bearer "+accessToken)

	client := http.Client{ //nolint:exhaustruct_v5
		Transport:     d.transport,
		CheckRedirect: httputil.StopRedirect,
		Timeout:       time.Duration(d.conf.Timeouts.GetStreamURLs) * time.Second,
	}
	resp, err := client.Do(req)
	if nil != err {
		return nil, "", "", fmt.Errorf("send get stream urls request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); nil != closeErr {
			err = errors.Join(err, fmt.Errorf("close get track stream urls response body: %w", closeErr))
		}
	}()

	switch code := resp.StatusCode; code {
	case http.StatusOK:
	case http.StatusUnauthorized:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return nil, "", "", fmt.Errorf("read 401 response body: %w", err)
		}

		expired, expiredErr := httputil.IsTokenExpiredResponse(respBytes)
		if nil != expiredErr {
			return nil, "", "", fmt.Errorf("check if 401 response is token expired: %w", expiredErr)
		}

		if expired {
			return nil, "", "", auth.ErrUnauthorized
		}

		invalid, invalidErr := httputil.IsTokenInvalidResponse(respBytes)
		if nil != invalidErr {
			return nil, "", "", fmt.Errorf("check if 401 response is token invalid: %w", invalidErr)
		}

		if invalid {
			return nil, "", "", auth.ErrUnauthorized
		}

		return nil, "", "", errors.New("unexpected 401 response")
	case http.StatusTooManyRequests:
		return nil, "", "", ErrTooManyRequests
	case http.StatusForbidden:
		respBytes, err := httputil.ReadResponseBody(resp.Body)
		if nil != err {
			return nil, "", "", fmt.Errorf("read 403 response body: %w", err)
		}

		rateLimited, rateLimitedErr := httputil.IsTooManyErrorResponse(resp, respBytes)
		if nil != rateLimitedErr {
			return nil, "", "", fmt.Errorf("check if 403 response is too many requests: %w", rateLimitedErr)
		}

		if rateLimited {
			return nil, "", "", ErrTooManyRequests
		}

		return nil, "", "", errors.New("unexpected 403 response")
	default:
		return nil, "", "", fmt.Errorf("unexpected response code %d", code)
	}

	respBytes, err := httputil.ReadResponseBody(resp.Body)
	if nil != err {
		return nil, "", "", fmt.Errorf("read 200 response body: %w", err)
	}

	var respBody struct {
		Data struct {
			Attributes struct {
				URI     string   `json:"uri"`
				Formats []string `json:"formats"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &respBody); nil != err {
		return nil, "", "", fmt.Errorf("decode 200 response body: %w", err)
	}

	manifestReader, err := decodeTrackManifestURI(respBody.Data.Attributes.URI)
	if nil != err {
		return nil, "", "", fmt.Errorf("decode track manifest uri: %w", err)
	}

	info, err := mpd.ParseStreamInfo(manifestReader)
	if nil != err {
		return nil, "", "", fmt.Errorf("parse stream info: %w", err)
	}

	ext, err = types.InferTrackExt(info.MIMEType, info.Codec)
	if nil != err {
		logger.
			Error().
			Err(err).
			Str("mime_type", info.MIMEType).
			Str("codec", info.Codec).
			Msg("Failed to infer track extension")

		return nil, "", "", fmt.Errorf("infer track extension: %w", err)
	}

	quality = trackManifestQuality(respBody.Data.Attributes.Formats, info)

	return &dashStream{
		Info:            *info,
		DownloadTimeout: time.Duration(d.conf.Timeouts.DownloadDashSegment) * time.Second,
	}, ext, quality, nil
}

const trackManifestDataURIPrefix = "data:application/dash+xml;base64,"

func decodeTrackManifestURI(uri string) (io.Reader, error) {
	if !strings.HasPrefix(uri, trackManifestDataURIPrefix) {
		return nil, errors.New("unexpected track manifest URI scheme")
	}

	b64 := strings.TrimPrefix(uri, trackManifestDataURIPrefix)
	if len(b64) == 0 {
		return nil, errors.New("empty track manifest data uri payload")
	}

	return base64.NewDecoder(base64.StdEncoding, strings.NewReader(b64)), nil
}

func trackManifestQuality(formats []string, info *mpd.StreamInfo) string {
	var sampleRate *int
	if info.SampleRate > 0 {
		sr := info.SampleRate
		sampleRate = &sr
	}

	var bitDepth *int
	for _, format := range formats {
		switch format {
		case "FLAC_HIRES":
			bd := 24
			bitDepth = &bd
		case "FLAC":
			if nil == bitDepth {
				bd := 16
				bitDepth = &bd
			}
		}
	}

	return types.FormatTrackQuality(info.Codec, bitDepth, sampleRate)
}

// authorizeMediaRequest validates URLs selected by playback manifests. Only the
// TIDAL API origin receives the account bearer token.
func authorizeMediaRequest(req *http.Request, accessToken string) error {
	host := strings.ToLower(req.URL.Hostname())
	if req.URL.Scheme != httpsScheme || req.URL.User != nil ||
		(req.URL.Port() != "" && req.URL.Port() != "443") ||
		(!strings.HasSuffix(host, ".tidal.com") && !strings.HasSuffix(host, ".wimpmusic.com")) {
		return errors.New("untrusted TIDAL media destination")
	}
	if host == "api.tidal.com" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}

	return nil
}
