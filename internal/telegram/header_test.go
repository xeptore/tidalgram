//nolint:exhaustruct_v5,wrapcheck // Test fixtures set the protocol fields under test.
package telegram //nolint:testpackage // Tests the real Bot API client and MTProto reply construction together.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/tidal"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

type headerTransport func(*http.Request) (*http.Response, error)

func (f headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

//nolint:forcetypeassert // Request type mismatches are test failures.
func TestDownloadHeaderBotAlbumAndCachedAudioReplies(t *testing.T) {
	t.Parallel()
	for _, kind := range []types.LinkKind{types.LinkKindTrack, types.LinkKindAlbum, types.LinkKindPlaylist} {
		t.Run(kind.String(), func(t *testing.T) {
			t.Parallel()
			u := headerTestUploader(t)
			art := testArtwork(t, 12)
			var sends int
			bot := headerTestBot(func(req *http.Request) (*http.Response, error) {
				sends++
				assert.True(t, strings.HasSuffix(req.URL.Path, "/sendMediaGroup"))
				if err := req.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // Only test client requests.
					return nil, err
				}
				defer func() { _ = req.MultipartForm.RemoveAll() }()
				assert.Equal(t, "34", req.FormValue("message_thread_id"))
				assert.Contains(t, req.FormValue("reply_parameters"), `"message_id":19`)
				var media []struct {
					Type    string `json:"type"`
					Media   string `json:"media"`
					Caption string `json:"caption"`
				}
				if err := json.Unmarshal([]byte(req.FormValue("media")), &media); err != nil {
					return nil, err
				}
				if !assert.Len(t, media, 2) {
					return nil, errors.New("bad media count")
				}
				for i, entry := range media {
					assert.Equal(t, "photo", entry.Type)
					if i == 0 {
						assert.Contains(t, entry.Caption, "#"+kind.String())
						assert.Contains(t, entry.Caption, "https://tidal.com/")
					} else {
						assert.Empty(t, entry.Caption)
					}
					cached := sends == 2 || (sends == 3 && i == 1) || (sends == 4 && i == 0)
					if cached {
						assert.Equal(t, []string{"cover-large", "card-large"}[i], entry.Media)
						continue
					}
					file, _, err := req.FormFile(strings.TrimPrefix(entry.Media, "attach://"))
					if err != nil {
						return nil, err
					}
					data, err := io.ReadAll(file)
					_ = file.Close()
					if err != nil {
						return nil, err
					}
					if i == 0 {
						assert.Equal(t, art, data)
					} else {
						config, decodeErr := png.DecodeConfig(bytes.NewReader(data))
						require.NoError(t, decodeErr)
						assert.Equal(t, 1280, config.Width)
					}
				}
				id := sends * 100

				return headerResponse(fmt.Sprintf(`{"ok":true,"result":[
					{"message_id":%d,"photo":[{"file_id":"cover-large","width":1280,"height":1280},
						{"file_id":"cover-small","width":80,"height":80}]},
					{"message_id":%d,"photo":[{"file_id":"card-large","width":1280,"height":1280}]}
				]}`, id, id+1)), nil
			})
			u.client = tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
				req, ok := input.(*tg.MessagesSendMediaRequest)
				if !assert.True(t, ok) {
					return errors.New("unexpected RPC")
				}
				assert.Positive(t, sends, "audio sent before header")
				reply, ok := req.ReplyTo.(*tg.InputReplyToMessage)
				if !assert.True(t, ok) {
					return errors.New("no audio reply target")
				}
				assert.Equal(t, sends*100, reply.ReplyToMsgID)
				assert.Equal(t, 34, reply.TopMsgID)
				assert.Equal(t, int64(42), req.Media.(*tg.InputMediaDocument).ID.(*tg.InputDocument).ID)

				return nil
			}))
			header := testHeader(kind, art)
			for request := 1; request <= 4; request++ {
				delivery := u.WithDownloadHeader(t.Context(), zerolog.Nop(), bot, header)
				require.Equal(t, request, sends)
				require.NoError(t, u.SendUploadedDocument(
					delivery,
					zerolog.Nop(),
					u.peer,
					UploadedDocument{ID: 42, FileReference: []byte{1}},
					TrackUpload{ID: "123"},
				))
				switch request {
				case 1:
					// Changing only the URL leaves both image IDs reusable.
					header.URL += "?share=2"
				case 2:
					art = testArtwork(t, 13)
					header.Artwork = art
				case 3:
					header.Metadata.Title += " (Remastered)"
				}
			}
		})
	}
}

func TestHeaderPhotoCacheAndDefiniteRejection(t *testing.T) {
	t.Parallel()
	for _, seed := range []int{0, 1, 2, 3} {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			u := headerTestUploader(t)
			images := []headerPhoto{
				makeHeaderPhoto("artwork", "png", []byte("art")),
				makeHeaderPhoto("title-card", "png", []byte("card")),
			}
			keys := []string{images[0].key, images[1].key}
			for i, key := range keys {
				if seed&(1<<i) != 0 {
					require.NoError(t, u.storage.storeUploadedPhoto("test:"+key, "expired"))
				}
			}
			var calls int
			send := func(_ context.Context, images []headerPhoto, caption string) ([]sentHeaderPhoto, error) {
				calls++
				assert.Equal(t, "caption", caption)
				if calls == 1 {
					for i, photo := range images {
						assert.Equal(t, seed&(1<<i) != 0, photo.cached == "expired")
					}
					if seed != 0 {
						return nil, &invalidHeaderPhotoError{cause: errors.New("invalid id")}
					}
				}
				for _, photo := range images {
					assert.Empty(t, photo.cached)
				}

				return []sentHeaderPhoto{{messageID: 10, cacheValue: "a"}, {messageID: 11, cacheValue: "b"}}, nil
			}
			id, err := u.deliverHeader(t.Context(), zerolog.Nop(), images, "test", "caption", send)
			require.NoError(t, err)
			require.Equal(t, 10, id)
			for i, key := range keys {
				cached, err := u.storage.uploadedPhoto("test:" + key)
				require.NoError(t, err)
				assert.Equal(t, []string{"a", "b"}[i], cached)
			}
			assert.NotEqual(t, keys[0], makeHeaderPhoto("artwork", "png", []byte("changed art")).key)
			assert.NotEqual(t, keys[1], makeHeaderPhoto("title-card", "png", []byte("changed card")).key)
		})
	}
}

func TestHeaderFailuresAndCancellation(t *testing.T) {
	t.Parallel()
	const (
		canceled      = "canceled"
		cacheFailures = "cache failures"
		failedCard    = "failed card"
		missingCover  = "missing cover"
		sendFailure   = "send failure"
	)
	for _, scenario := range []string{missingCover, failedCard, sendFailure, cacheFailures, canceled} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			u := headerTestUploader(t)
			header := testHeader(types.LinkKindPlaylist, testArtwork(t, 18))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case missingCover:
				header.Artwork = nil
			case failedCard:
				// One grapheme whose shaped ink exceeds the full card at every size.
				header.Metadata.Title = "W" + strings.Repeat("\u0302", 140)
			case cacheFailures:
				require.NoError(t, u.storage.Close())
			case canceled:
				cancel()
			}
			var calls int
			bot := headerTestBot(func(req *http.Request) (*http.Response, error) {
				calls++
				if err := req.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // Only test client requests.
					return nil, err
				}
				defer func() { _ = req.MultipartForm.RemoveAll() }()
				switch scenario {
				case missingCover, failedCard:
					assert.True(t, strings.HasSuffix(req.URL.Path, "/sendPhoto"))
					assert.Contains(t, req.FormValue("caption"), "#playlist")

					return headerResponse(`{"ok":true,"result":{"message_id":49}}`), nil
				case cacheFailures:
					return headerResponse(`{"ok":true,"result":[{"message_id":49,"photo":[{"file_id":"a"}]},
						{"message_id":50,"photo":[{"file_id":"b"}]}]}`), nil
				case sendFailure:
					return nil, context.DeadlineExceeded
				default:
					return headerResponse(`{"ok":true,"result":[{"message_id":49}]}`), nil
				}
			})
			result := u.WithDownloadHeader(ctx, zerolog.Nop(), bot, header)
			reply, _ := result.Value(headerReplyKey{}).(downloadHeaderReply)
			switch scenario {
			case canceled:
				assert.Zero(t, calls)
				require.ErrorIs(t, result.Err(), context.Canceled)
			case sendFailure:
				assert.Equal(t, 1, calls, "ambiguous send repeated")
				assert.Zero(t, reply.messageID)
				require.NoError(t, result.Err())
				var audioSent bool
				u.client = tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
					req, ok := input.(*tg.MessagesSendMediaRequest)
					if !ok {
						return fmt.Errorf("unexpected audio request %T", input)
					}
					assert.Nil(t, req.ReplyTo)
					audioSent = true

					return nil
				}))
				require.NoError(t, u.SendUploadedDocument(
					result,
					zerolog.Nop(),
					u.peer,
					UploadedDocument{ID: 42, FileReference: []byte{1}},
					TrackUpload{ID: "123"},
				))
				assert.True(t, audioSent)
			default:
				assert.Equal(t, 1, calls)
				assert.Equal(t, 49, reply.messageID)
			}
		})
	}
}

func TestDownloadHeaderConcurrentReplies(t *testing.T) {
	t.Parallel()
	u := headerTestUploader(t)
	var calls atomic.Int32
	bot := headerTestBot(func(req *http.Request) (*http.Response, error) {
		if err := req.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // Only test client requests.
			return nil, err
		}
		defer func() { _ = req.MultipartForm.RemoveAll() }()
		id := calls.Add(1)

		return headerResponse(fmt.Sprintf(`{"ok":true,"result":[{"message_id":%d},{"message_id":%d}]}`, id, id+10)), nil
	})
	ids := make(chan int, 2)
	for _, shade := range []uint8{1, 2} {
		header := testHeader(types.LinkKindTrack, testArtwork(t, shade))
		go func() {
			result := u.WithDownloadHeader(t.Context(), zerolog.Nop(), bot, header)
			reply, _ := result.Value(headerReplyKey{}).(downloadHeaderReply)
			ids <- reply.messageID
		}()
	}
	assert.ElementsMatch(t, []int{1, 2}, []int{<-ids, <-ids})
}

func TestHeaderCaptionLimit(t *testing.T) {
	t.Parallel()
	h := testHeader(types.LinkKindAlbum, nil)
	h.Metadata.Title = strings.Repeat("🎵", 1010)
	caption := h.caption()
	assert.LessOrEqual(t, len(utf16.Encode([]rune(caption))), 1024)
	assert.Contains(t, caption, "…\nALBUM · 2025 · 1 track")
	assert.Contains(t, caption, h.URL)
}

func headerTestUploader(t *testing.T) *Uploader {
	t.Helper()
	storage, err := NewStorage(filepath.Join(t.TempDir(), "telegram.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = storage.Close() })

	return &Uploader{
		storage: storage,
		peer:    InputPeer{InputPeerClass: &tg.InputPeerChannel{ChannelID: 123}, isChannel: true},
	}
}

func headerTestBot(transport headerTransport) *gotgbot.Bot {
	bot := &gotgbot.Bot{
		Token:     "7:fake",
		BotClient: &gotgbot.BaseBotClient{Client: http.Client{Transport: transport}},
	}
	bot.Id = 7

	return bot
}

func headerResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func testHeader(kind types.LinkKind, art []byte) DownloadHeader {
	return DownloadHeader{
		Link:     types.Link{Kind: kind, ID: "123"},
		URL:      "https://tidal.com/" + kind.String() + "/123",
		Metadata: tidal.HeaderMetadata{Title: "The Title", Byline: "Artist", Year: 2025, TrackCount: 1},
		Artwork:  art,
		Request:  &gotgbot.ReplyParameters{MessageId: 19},
		ChatID:   -1_000_000_000_123,
		ThreadID: 34,
	}
}

func testArtwork(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(15, 15, color.Gray{Y: shade})
	var out bytes.Buffer
	require.NoError(t, png.Encode(&out, img))

	return out.Bytes()
}

//nolint:forcetypeassert // Request type mismatches are test failures.
func TestHeaderMTProtoDeliveryAndNewAudio(t *testing.T) {
	t.Parallel()
	u := headerTestUploader(t)
	u.peer = InputPeer{InputPeerClass: &tg.InputPeerUser{UserID: 9}}
	u.conf.Upload.Threads = 1
	var uploads, albums, audio int
	invoker := telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.UploadSaveFilePartRequest:
			*output.(*tg.BoolBox) = tg.BoolBox{Bool: &tg.BoolTrue{}}
		case *tg.MessagesUploadMediaRequest:
			_, ok := req.Media.(*tg.InputMediaUploadedPhoto)
			assert.True(t, ok)
			uploads++
			*output.(*tg.MessageMediaBox) = tg.MessageMediaBox{MessageMedia: testMTProtoPhoto(uploads)}
		case *tg.MessagesSendMultiMediaRequest:
			albums++
			for i, entry := range req.MultiMedia {
				photo := entry.Media.(*tg.InputMediaPhoto).ID.(*tg.InputPhoto)
				assert.Equal(t, int64(i+1), photo.ID)
				assert.Equal(t, i == 0, strings.Contains(entry.Message, "#album"))
			}
			first := albums * 10
			*output.(*tg.UpdatesBox) = tg.UpdatesBox{Updates: &tg.Updates{Updates: []tg.UpdateClass{
				&tg.UpdateNewMessage{Message: &tg.Message{ID: first + 1, Media: testMTProtoPhoto(2)}},
				&tg.UpdateNewMessage{Message: &tg.Message{ID: first, Media: testMTProtoPhoto(1)}},
			}}}
		case *tg.MessagesSendMediaRequest:
			audio++
			assert.Equal(t, albums, audio)
			assert.Equal(t, albums*10, req.ReplyTo.(*tg.InputReplyToMessage).ReplyToMsgID)
			_, ok := req.Media.(*tg.InputMediaUploadedDocument)
			assert.True(t, ok)
			*output.(*tg.UpdatesBox) = tg.UpdatesBox{Updates: &tg.Updates{Updates: []tg.UpdateClass{
				&tg.UpdateNewMessage{Message: &tg.Message{ID: 90, Media: &tg.MessageMediaDocument{
					Document: &tg.Document{ID: 42, FileReference: []byte{2}},
				}}},
			}}}
		case *tg.MessagesSetTypingRequest:
			*output.(*tg.BoolBox) = tg.BoolBox{Bool: &tg.BoolTrue{}}
		default:
			return fmt.Errorf("unexpected RPC %T", input)
		}

		return nil
	})
	u.client = tg.NewClient(invoker)
	u.pool = &dcPool{invoker: invoker}
	header := testHeader(types.LinkKindAlbum, testArtwork(t, 11))
	audioPath := filepath.Join(t.TempDir(), "song.flac")
	require.NoError(t, os.WriteFile(audioPath, []byte("fLaC test sound"), 0o600))
	coverPath := filepath.Join(t.TempDir(), "cover.png")
	require.NoError(t, os.WriteFile(coverPath, header.Artwork, 0o600))
	bot := headerTestBot(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("bot cannot send into the uploader's private chat")
	})

	for range 2 {
		ctx := u.WithDownloadHeader(t.Context(), zerolog.Nop(), bot, header)
		_, err := u.UploadAndSend(ctx, zerolog.Nop(), u.peer, TrackUpload{
			ID: "123", AudioPath: audioPath, CoverPath: coverPath,
		})
		require.NoError(t, err)
	}
	assert.Equal(t, 2, albums)
	assert.Equal(t, 2, uploads, "second delivery must reuse both photo references")
	assert.Equal(t, 2, audio)
}

func testMTProtoPhoto(id int) *tg.MessageMediaPhoto {
	return &tg.MessageMediaPhoto{
		Photo: &tg.Photo{ID: int64(id), FileReference: []byte{1}},
	}
}
