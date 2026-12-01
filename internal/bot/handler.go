package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers"
	"github.com/rs/zerolog"
	"github.com/samber/lo"
	"golang.org/x/sync/semaphore"

	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/telegram"
	"github.com/xeptore/tidalgram/internal/tidal"
	"github.com/xeptore/tidalgram/internal/tidal/types"
)

const (
	tidalLoginCommand = "tidal_login"
	codeBlockOpenTxt  = "```txt"
	codeBlockClose    = "```"
)

var ErrNotPapaOrMama = errors.New("bot: sender is not papa or mama")

func NewChainHandler(handlers ...handlers.Response) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		for _, handler := range handlers {
			if err := handler(b, u); nil != err {
				if errors.Is(err, ErrNotPapaOrMama) {
					return ext.EndGroups
				}

				return err
			}
		}

		return ext.ContinueGroups
	}
}

func NewPapaOrMamaOnlyGuard(papaID int64, mamaID int64) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		if u.EffectiveSender == nil {
			return ErrNotPapaOrMama
		}

		senderID := u.EffectiveSender.Id()
		if senderID == 0 || (senderID != papaID && senderID != mamaID) {
			return ErrNotPapaOrMama
		}

		return nil
	}
}

func NewTidalURLHandler(
	ctx context.Context,
	logger zerolog.Logger,
	td *tidal.Client,
	conf config.Bot,
	up *telegram.Uploader,
	worker *Worker,
) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		logger := logger.
			With().
			Int64("chat_id", u.EffectiveMessage.Chat.Id).
			Int64("message_id", u.EffectiveMessage.MessageId).
			Int64("sender_id", u.EffectiveSender.Id()).
			Logger()

		msgID := u.EffectiveMessage.MessageId
		sendOpt := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
			ParseMode: gotgbot.ParseModeMarkdown,
			ReplyParameters: &gotgbot.ReplyParameters{ //nolint:exhaustruct_v5
				MessageId: msgID,
			},
		}
		chatID := u.EffectiveMessage.Chat.Id

		send := func(ctx context.Context, msg string) error {
			if _, err := b.SendMessageWithContext(ctx, chatID, msg, sendOpt); err != nil {
				return fmt.Errorf("send message: %w", err)
			}

			return nil
		}

		jobCtx, release, ok := worker.TryAcquireJob(ctx)
		if !ok {
			msg := "🈵 Another download is in progress. Try again later."
			return send(ctx, msg)
		}
		defer release()

		links := extractMessageLinks(u.EffectiveMessage)
		if len(links) == 0 {
			return nil
		}

		msg := strings.Join(
			append(
				[]string{"🚧 Downloading links:"},
				lo.Map(links, func(link types.Link, _ int) string {
					return link.Kind.String() + ": `" + link.ID + "`"
				})...,
			),
			"\n",
		)
		if err := send(jobCtx, msg); err != nil {
			return err
		}

		for i, link := range links {
			timer := time.NewTimer(time.Duration(i) * time.Second)
			select {
			case <-jobCtx.Done():
			case <-timer.C:
			}
			timer.Stop()
			if jobCtx.Err() != nil {
				return sendCancellationNotice(jobCtx, send, downloadCanceledMessage(jobCtx))
			}

			msg := "🚧 Downloading " + link.Kind.String() + " `" + link.ID + "`..."
			if err := send(jobCtx, msg); err != nil {
				return err
			}

			logger.Debug().Str("link_id", link.ID).Str("link_kind", link.Kind.String()).Msg("Parsed link")
			if err := td.TryDownloadLink(jobCtx, logger, link); err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					return send(jobCtx, "⌛️ Download request timed out. You might need to increase the timeout.")
				case errors.Is(err, context.Canceled):
					return sendCancellationNotice(jobCtx, send, downloadCanceledMessage(jobCtx))
				case errors.Is(err, tidal.ErrLoginRequired):
					return send(jobCtx, "🔑 Tidal login required. Use /"+tidalLoginCommand+" command to authorize the bot.")
				case errors.Is(err, tidal.ErrTokenRefreshed):
					return send(jobCtx, "🔄 Tidal login token just got refreshed. Retry in a few seconds.")
				case errors.Is(err, tidal.ErrUnsupportedArtistLinkKind):
					return send(jobCtx, "🈲 Artist links are not supported yet.")
				case errors.Is(err, tidal.ErrUnsupportedVideoLinkKind):
					return send(jobCtx, "🈲 Video links are not supported yet.")
				}

				msg := strings.Join(
					[]string{
						"❌ Failed to download " + link.Kind.String() + " `" + link.ID + "`. Insult logs for details.",
						"",
						codeBlockOpenTxt,
						err.Error(),
						codeBlockClose,
					},
					"\n",
				)
				if err := send(jobCtx, msg); err != nil {
					return err
				}

				logger.Error().Err(err).Msg("failed to download link")

				return nil
			}

			msg = "📤 Tidal " + link.Kind.String() + " `" + link.ID + "` downloaded. Uploading to Telegram..."
			if err := send(jobCtx, msg); err != nil {
				return err
			}

			notifyEmptyVolume := func(volume int) error {
				return send(jobCtx, fmt.Sprintf("No stream-ready tracks for volume %d.", volume))
			}
			if err := up.Upload(
				jobCtx,
				logger,
				td.DownloadsDirFs,
				link,
				notifyEmptyVolume,
			); err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					return send(jobCtx, "⌛️ Upload request timed out. You might need to increase the timeout.")
				case errors.Is(err, context.Canceled):
					if errors.Is(context.Cause(jobCtx), ErrJobCanceled) {
						return sendCancellationNotice(jobCtx, send, "⏹️ Upload was canceled.")
					}

					msg := "♿️ Bot is shutting down. Upload was not completed. Try again after bot restart."

					return sendCancellationNotice(jobCtx, send, msg)
				}

				msg := strings.Join(
					[]string{
						"❌ Failed to upload to Telegram. Insult logs for details.",
						"",
						codeBlockOpenTxt,
						err.Error(),
						codeBlockClose,
					},
					"\n",
				)
				if err := send(jobCtx, msg); err != nil {
					return err
				}

				logger.Error().Err(err).Msg("failed to upload to Telegram")

				return nil
			}

			msg = "✅ Tidal " + link.Kind.String() + " `" + link.ID + "` was successfully uploaded."
			if err := send(jobCtx, msg); err != nil {
				return err
			}
		}

		return send(jobCtx, "✅ Tidal links were successfully uploaded.")
	}
}

// A terminal notice can still be sent after the job context has ended.
func sendCancellationNotice(ctx context.Context, send func(context.Context, string) error, msg string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), botNotificationTimeout)
	defer cancel()

	return send(ctx, msg)
}

func downloadCanceledMessage(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), ErrJobCanceled) {
		return "⏹️ Download was canceled."
	}

	return "♿️ Bot is shutting down. Download was not completed. Try again after bot restart."
}

func NewHelloCommandHandler(ctx context.Context, papaID int64, mamaID int64) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		sendOpt := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
			ParseMode: gotgbot.ParseModeMarkdown,
			ReplyParameters: &gotgbot.ReplyParameters{ //nolint:exhaustruct_v5
				MessageId: u.EffectiveMessage.MessageId,
			},
		}
		senderID := u.EffectiveSender.Id()
		chatID := u.EffectiveMessage.Chat.Id

		msg := "Hello! 👋🏻"
		switch senderID {
		case papaID:
			msg = "Hello, papa! 👋🏻"
		case mamaID:
			msg = "Hello, mama! 👋🏻"
		}

		if _, err := b.SendMessageWithContext(ctx, chatID, msg, sendOpt); err != nil {
			return fmt.Errorf("send message: %w", err)
		}

		return nil
	}
}

func NewCancelCommandHandler(ctx context.Context, worker *Worker) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		sendOpt := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
			ParseMode: gotgbot.ParseModeMarkdown,
			ReplyParameters: &gotgbot.ReplyParameters{ //nolint:exhaustruct_v5
				MessageId: u.EffectiveMessage.MessageId,
			},
		}
		chatID := u.EffectiveMessage.Chat.Id

		if !worker.CancelJob() {
			return nil
		}

		if _, err := b.SendMessageWithContext(ctx, chatID, "Cancel request sent.", sendOpt); nil != err {
			return fmt.Errorf("send message: %w", err)
		}

		return nil
	}
}

func NewTidalLoginCommandHandler(ctx context.Context, logger zerolog.Logger, td *tidal.Client) handlers.Response {
	sem := semaphore.NewWeighted(1)

	return func(b *gotgbot.Bot, u *ext.Context) error {
		logger := logger.
			With().
			Int64("chat_id", u.EffectiveMessage.Chat.Id).
			Int64("message_id", u.EffectiveMessage.MessageId).
			Int64("sender_id", u.EffectiveSender.Id()).
			Logger()

		sendOpt := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
			ParseMode: gotgbot.ParseModeMarkdown,
			ReplyParameters: &gotgbot.ReplyParameters{ //nolint:exhaustruct_v5
				MessageId: u.EffectiveMessage.MessageId,
			},
		}
		chatID := u.EffectiveMessage.Chat.Id

		send := func(ctx context.Context, msg string) error {
			if _, err := b.SendMessageWithContext(ctx, chatID, msg, sendOpt); nil != err {
				return fmt.Errorf("send message: %w", err)
			}

			return nil
		}

		if !sem.TryAcquire(1) {
			msg := "🈵 Another login flow is in progress. Try again later."
			return send(ctx, msg)
		}
		defer sem.Release(1)

		loginCtx, cancelLogin := context.WithCancel(ctx)
		defer cancelLogin()
		link, wait, err := td.TryInitiateLoginFlow(loginCtx, logger)
		if nil != err {
			if errors.Is(err, context.DeadlineExceeded) {
				msg := "⏳ Tidal login request timed out. You might need to increase the timeout."
				return send(ctx, msg)
			}

			if errors.Is(err, context.Canceled) {
				msg := "♿️ Bot is shutting down. Login flow is not completed."
				return sendCancellationNotice(ctx, send, msg)
			}

			msg := strings.Join(
				[]string{
					"❌ Failed to initiate login flow. Necessary information is logged.",
					"",
					codeBlockOpenTxt,
					err.Error(),
					codeBlockClose,
				},
				"\n",
			)
			if err := send(ctx, msg); nil != err {
				return err
			}

			logger.Error().Err(err).Msg("failed to initiate login flow")

			return nil
		}

		defer func() {
			cancelLogin()
			for err := range wait {
				if nil != err && !errors.Is(err, context.Canceled) {
					logger.Warn().Err(err).Msg("Login polling ended after the handler exited")
				}
			}
		}()

		msg := strings.Join(
			[]string{
				"🚀 Tidal login flow initiated. Please visit the following link to authorize the bot:",
				"🔗 " + link.URL,
				"",
				"⏳ The link will expire in **" + link.ExpiresIn.String() + "**.",
				"🔔 You will be notified when the login flow is complete.",
			},
			"\n",
		)
		if err := send(loginCtx, msg); nil != err {
			return err
		}

		if err := <-wait; nil != err {
			if errors.Is(err, tidal.ErrLoginLinkExpired) {
				msg := "⏳ Login link expired. You might need to start the login flow again."
				return send(ctx, msg)
			}

			if errors.Is(err, context.Canceled) {
				msg := "♿️ Bot is shutting down. Login flow is not completed."
				return sendCancellationNotice(ctx, send, msg)
			}

			msg := strings.Join(
				[]string{
					"❌ Login wait failed due to unexpected error. See logs for details.",
					"",
					codeBlockOpenTxt,
					err.Error(),
					codeBlockClose,
				},
				"\n",
			)
			if err := send(ctx, msg); nil != err {
				return err
			}

			logger.Error().Err(err).Msg("failed to login wait")

			return nil
		}

		msg = "✅ Login successful. You can now use the bot to download Tidal links."

		return send(ctx, msg)
	}
}

func NewTidalAuthStatusCommandHandler(ctx context.Context, td *tidal.Client) handlers.Response {
	return func(b *gotgbot.Bot, u *ext.Context) error {
		expiresAt := td.AuthExpiresAt()
		var status string
		switch {
		case expiresAt.IsZero():
			status = "Tidal login is required."
		case !expiresAt.After(time.Now()):
			status = "The Tidal access token has expired."
		default:
			status = "The Tidal access token expires at " + expiresAt.UTC().Format(time.RFC3339) + "."
		}

		if _, err := b.SendMessageWithContext(ctx, u.EffectiveMessage.Chat.Id, status, nil); err != nil {
			return fmt.Errorf("send Tidal auth status: %w", err)
		}

		return nil
	}
}
