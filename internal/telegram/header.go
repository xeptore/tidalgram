package telegram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/rs/zerolog"
	"github.com/sethvargo/go-retry"

	"github.com/xeptore/tidalgram/internal/tidal"
	"github.com/xeptore/tidalgram/internal/tidal/types"
	"github.com/xeptore/tidalgram/internal/titlecard"
)

type DownloadHeader struct {
	Link             types.Link
	URL              string
	Metadata         tidal.HeaderMetadata
	Artwork          []byte
	Request          *gotgbot.ReplyParameters
	ChatID, ThreadID int64
}

type headerPhoto struct {
	filename string
	data     []byte
	key      string
	cached   string
}

type sentHeaderPhoto struct {
	messageID  int
	cacheValue string
}

type headerReplyKey struct{}

type downloadHeaderReply struct {
	messageID int
	threadID  int
}

// WithDownloadHeader sends a header to the audio destination and returns a
// context carrying its message ID for this request's audio sends.
func (u *Uploader) WithDownloadHeader(
	ctx context.Context,
	logger zerolog.Logger,
	bot *gotgbot.Bot,
	header DownloadHeader,
) context.Context {
	if ctx.Err() != nil {
		return ctx
	}
	images := prepareHeaderPhotos(ctx, logger, header)
	if len(images) == 0 || ctx.Err() != nil {
		return ctx
	}

	prefix := "mtproto"
	send := u.sendMTProtoHeader
	var threadID int
	if u.sharesBotChat(header.ChatID) {
		prefix = "bot:" + strconv.FormatInt(bot.Id, 10)
		threadID = int(header.ThreadID)
		send = func(ctx context.Context, photos []headerPhoto, caption string) ([]sentHeaderPhoto, error) {
			return sendBotHeader(ctx, bot, header, photos, caption)
		}
	}
	sent, err := u.deliverHeader(ctx, logger, images, prefix, header.caption(), send)
	if err != nil {
		// Bot client transport errors can include the token in the request URL.
		logger.Warn().Str("error", redactBotError(err, bot.Token)).Msg("Download header failed")
		return ctx
	}
	logger.Info().Int("header_message_id", sent).Int("photo_count", len(images)).Msg("Download header delivered")

	return context.WithValue(ctx, headerReplyKey{}, downloadHeaderReply{messageID: sent, threadID: threadID})
}

func redactBotError(err error, token string) string {
	if token == "" {
		return err.Error()
	}

	return strings.ReplaceAll(err.Error(), token, "[redacted]")
}

func (u *Uploader) sharesBotChat(chatID int64) bool {
	peer, err := messagePeerFrom(u.peer)
	if err != nil {
		return false
	}
	switch peer.Kind {
	case PeerKindChat:
		return chatID == -peer.ID
	case PeerKindChannel:
		return chatID == -1_000_000_000_000-peer.ID
	case PeerKindUnknown, PeerKindUser:
		// Private chats are account-specific even when the recipient is the same.
	}

	return false
}

func prepareHeaderPhotos(ctx context.Context, logger zerolog.Logger, header DownloadHeader) []headerPhoto {
	images := make([]headerPhoto, 0, 2)
	if len(header.Artwork) != 0 {
		config, format, err := image.DecodeConfig(bytes.NewReader(header.Artwork))
		if err == nil && config.Width == config.Height {
			images = append(images, makeHeaderPhoto("artwork", format, header.Artwork))
		} else {
			logger.Warn().Err(err).Msg("Official square artwork could not be read")
		}
	}
	if len(images) == 0 {
		logger.Debug().Msg("Download header has no official artwork")
	}
	card, err := titlecard.Render(ctx, header.Metadata.Title, header.Metadata.Byline, header.details(false))
	if err == nil {
		images = append(images, makeHeaderPhoto("title-card", "png", card))
	} else {
		logger.Warn().Err(err).Msg("Could not render download title card")
	}

	return images
}

func makeHeaderPhoto(role, format string, data []byte) headerPhoto {
	digest := sha256.Sum256(data)
	return headerPhoto{
		filename: role + "." + format,
		data:     data,
		key:      role + ":" + hex.EncodeToString(digest[:]),
		cached:   "",
	}
}

type headerSend func(context.Context, []headerPhoto, string) ([]sentHeaderPhoto, error)

// invalidHeaderPhotoError marks a definite server rejection. It is safe to rebuild
// the group in this case; ambiguous send failures must never trigger resends.
type invalidHeaderPhotoError struct {
	cause error
}

func (e *invalidHeaderPhotoError) Error() string {
	return e.cause.Error()
}

func (u *Uploader) deliverHeader(
	ctx context.Context, logger zerolog.Logger, images []headerPhoto, prefix, caption string, send headerSend,
) (int, error) {
	for i := range images {
		images[i].key = prefix + ":" + images[i].key
		cached, err := u.storage.uploadedPhoto(images[i].key)
		if err != nil {
			logger.Warn().Err(err).Msg("Could not read header photo cache")
		}
		images[i].cached = cached
		logger.Debug().Str("photo", images[i].filename).Bool("cache_hit", cached != "").Msg("Resolved header photo")
	}
	sent, err := send(ctx, images, caption)
	var invalid *invalidHeaderPhotoError
	if errors.As(err, &invalid) && ctx.Err() == nil {
		rebuild := false
		for i := range images {
			if images[i].cached == "" {
				continue
			}
			if err := u.storage.invalidateUploadedPhoto(images[i].key, images[i].cached); err != nil {
				logger.Warn().Err(err).Msg("Could not invalidate cached header photo")
			}
			images[i].cached = ""
			rebuild = true
		}
		if rebuild {
			logger.Debug().Msg("Re-uploading header after cached photo rejection")
			sent, err = send(ctx, images, caption)
		}
	}
	if err != nil {
		return 0, err
	}
	if len(sent) == 0 || sent[0].messageID == 0 {
		return 0, errors.New("telegram returned no download header message")
	}
	if len(sent) != len(images) {
		logger.Warn().Int("returned_photo_count", len(sent)).Msg("Incomplete Telegram download header response")
		return sent[0].messageID, nil
	}
	for i, photo := range sent {
		if photo.cacheValue == "" {
			continue
		}
		if err := u.storage.storeUploadedPhoto(images[i].key, photo.cacheValue); err != nil {
			logger.Warn().Err(err).Msg("Could not cache uploaded header photo")
		}
	}

	return sent[0].messageID, nil
}

func sendBotHeader(
	ctx context.Context, bot *gotgbot.Bot, header DownloadHeader, photos []headerPhoto, caption string,
) ([]sentHeaderPhoto, error) {
	var messages []gotgbot.Message
	// Only retry a definite rate-limit rejection, rebuilding multipart readers.
	err := retry.Do(ctx, retry.WithMaxRetries(3, retry.NewConstant(time.Second)), func(ctx context.Context) error {
		media := make([]gotgbot.InputMedia, 0, len(photos))
		for i, photo := range photos {
			input := gotgbot.InputFileByID(photo.cached)
			if photo.cached == "" {
				input = gotgbot.InputFileByReader(photo.filename, bytes.NewReader(photo.data))
			}
			entry := gotgbot.InputMediaPhoto{Media: input} //nolint:exhaustruct_v5 // Photo uses plain text.
			if i == 0 {
				entry.Caption = caption
			}
			media = append(media, entry)
		}
		var err error
		if len(media) == 1 {
			var msg *gotgbot.Message
			opts := &gotgbot.SendPhotoOpts{ //nolint:exhaustruct_v5
				Caption: caption, MessageThreadId: header.ThreadID, ReplyParameters: header.Request,
				DisableNotification: true,
			}
			msg, err = bot.SendPhotoWithContext(ctx, header.ChatID, media[0].GetMedia(), opts)
			if err == nil && msg != nil {
				messages = []gotgbot.Message{*msg}
			}
		} else {
			opts := &gotgbot.SendMediaGroupOpts{ //nolint:exhaustruct_v5
				MessageThreadId: header.ThreadID, ReplyParameters: header.Request, DisableNotification: true,
			}
			messages, err = bot.SendMediaGroupWithContext(ctx, header.ChatID, media, opts)
		}
		var apiErr *gotgbot.TelegramError
		if err == nil {
			return nil
		}
		if !errors.As(err, &apiErr) {
			return fmt.Errorf("send Bot API header: %w", err)
		}
		if apiErr.Code == 400 && invalidBotPhoto(apiErr.Description) {
			return &invalidHeaderPhotoError{cause: err}
		}
		if apiErr.Code == 429 && apiErr.ResponseParams != nil && apiErr.ResponseParams.RetryAfter > 0 {
			wait := time.NewTimer(time.Duration(apiErr.ResponseParams.RetryAfter) * time.Second)
			defer wait.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait.C:
				return retry.RetryableError(fmt.Errorf("telegram header rate limit: %w", err))
			}
		}

		return fmt.Errorf("send Bot API header: %w", err)
	})
	if err != nil {
		return nil, fmt.Errorf("send download header: %w", err)
	}
	sent := make([]sentHeaderPhoto, 0, len(messages))
	for _, msg := range messages {
		sent = append(sent, sentHeaderPhoto{messageID: int(msg.MessageId), cacheValue: largestBotPhoto(msg.Photo)})
	}

	return sent, nil
}

func invalidBotPhoto(description string) bool {
	description = strings.ToLower(description)
	return strings.Contains(description, "wrong file identifier") ||
		strings.Contains(description, "wrong remote file identifier") ||
		strings.Contains(description, "file reference expired") ||
		strings.Contains(description, "file_reference") ||
		strings.Contains(description, "file_id_invalid")
}

func largestBotPhoto(photos []gotgbot.PhotoSize) string {
	if len(photos) == 0 {
		return ""
	}

	return slices.MaxFunc(photos, func(a, b gotgbot.PhotoSize) int {
		return int(a.Width*a.Height - b.Width*b.Height)
	}).FileId
}

func (h DownloadHeader) details(withDuration bool) string {
	fields := []string{strings.ToUpper(h.Link.Kind.String())}
	if h.Metadata.Year > 0 {
		fields = append(fields, strconv.Itoa(h.Metadata.Year))
	}
	if count := h.Metadata.TrackCount; count > 0 {
		label := " tracks"
		if count == 1 {
			label = " track"
		}
		fields = append(fields, strconv.Itoa(count)+label)
	}
	if seconds := h.Metadata.Duration; seconds > 0 && (withDuration || h.Link.Kind == types.LinkKindTrack) {
		fields = append(fields, fmt.Sprintf("%d:%02d", seconds/60, seconds%60))
	}

	return strings.Join(fields, " · ")
}

func (h DownloadHeader) caption() string {
	// Keep details and hashtags searchable when title/creator strings are long.
	url := h.URL
	if len(utf16.Encode([]rune(url))) > 512 {
		url = "https://tidal.com/browse/" + h.Link.Kind.String() + "/" + h.Link.ID
	}
	tail := strings.Join([]string{h.details(true), url, "#" + h.Link.Kind.String() + " #Tidalgram"}, "\n")
	name := strings.TrimSpace(h.Metadata.Title)
	if byline := strings.TrimSpace(h.Metadata.Byline); byline != "" {
		name = strings.TrimSpace(name + "\n" + byline)
	}
	if name == "" {
		return tail
	}
	budget := 1023 - len(utf16.Encode([]rune(tail)))
	var used int
	for i, r := range name {
		used += utf16.RuneLen(r)
		if used >= budget {
			return name[:i] + "…\n" + tail
		}
	}

	return name + "\n" + tail
}
