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
	"golang.org/x/sync/semaphore"

	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/telegram"
	"github.com/xeptore/tidalgram/internal/tidal"
)

const tidalLoginCommand = "tidal_login"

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
		if u.EffectiveMessage == nil || u.EffectiveSender == nil || !u.EffectiveSender.IsUser() {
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
			logger.Debug().Msg("Download job declined because another job is active")
			msg := "🈵 Another download is in progress. Try again later."

			return send(ctx, msg)
		}
		defer release()

		links := extractMessageLinks(u.EffectiveMessage)
		if len(links) == 0 {
			return nil
		}

		jobStarted := time.Now()
		logger.Info().Int("link_count", len(links)).Msg("Download job started")

		var notice strings.Builder
		notice.WriteString("🚧 Downloading links:")
		for _, link := range links {
			notice.WriteByte('\n')
			notice.WriteString(link.Kind.String())
			notice.WriteString(": `")
			notice.WriteString(link.ID)
			notice.WriteByte('`')
		}
		if err := send(jobCtx, notice.String()); err != nil {
			return err
		}

		for i, link := range links {
			linkLogger := logger.With().
				Str("link_id", link.ID).
				Str("link_kind", link.Kind.String()).
				Logger()
			timer := time.NewTimer(time.Duration(i) * time.Second)
			select {
			case <-jobCtx.Done():
			case <-timer.C:
			}
			timer.Stop()
			if jobCtx.Err() != nil {
				linkLogger.Info().Err(context.Cause(jobCtx)).Msg("Job canceled before downloading link")

				return sendCancellationNotice(jobCtx, send, downloadCanceledMessage(jobCtx))
			}

			msg := "🚧 Downloading " + link.Kind.String() + " `" + link.ID + "`..."
			if err := send(jobCtx, msg); err != nil {
				return err
			}

			downloadStarted := time.Now()
			linkLogger.Debug().Msg("Downloading TIDAL link")
			if err := td.TryDownloadLink(jobCtx, linkLogger, link); err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					linkLogger.Warn().Dur("elapsed", time.Since(downloadStarted)).Msg("TIDAL download timed out")

					return send(jobCtx, "⌛️ Download request timed out. You might need to increase the timeout.")
				case errors.Is(err, context.Canceled):
					linkLogger.Info().
						Err(context.Cause(jobCtx)).
						Dur("elapsed", time.Since(downloadStarted)).
						Msg("TIDAL download canceled")

					return sendCancellationNotice(jobCtx, send, downloadCanceledMessage(jobCtx))
				case errors.Is(err, tidal.ErrLoginRequired):
					linkLogger.Warn().Msg("TIDAL download requires login")

					return send(jobCtx, "🔑 Tidal login required. Use /"+tidalLoginCommand+" command to authorize the bot.")
				case errors.Is(err, tidal.ErrTokenRefreshed):
					linkLogger.Warn().Msg("TIDAL download stopped after token refresh")

					return send(jobCtx, "🔄 Tidal login token just got refreshed. Retry in a few seconds.")
				case errors.Is(err, tidal.ErrUnsupportedArtistLinkKind):
					linkLogger.Debug().Msg("Unsupported TIDAL link kind")

					return send(jobCtx, "🈲 Artist links are not supported yet.")
				case errors.Is(err, tidal.ErrUnsupportedVideoLinkKind):
					linkLogger.Debug().Msg("Unsupported TIDAL link kind")

					return send(jobCtx, "🈲 Video links are not supported yet.")
				}

				linkLogger.Error().Err(err).Dur("elapsed", time.Since(downloadStarted)).Msg("TIDAL download failed")

				return send(jobCtx, "❌ Failed to download "+link.Kind.String()+" `"+link.ID+"`. See logs for details.")
			}

			linkLogger.Info().Dur("elapsed", time.Since(downloadStarted)).Msg("TIDAL download completed")
			msg = "📤 Tidal " + link.Kind.String() + " `" + link.ID + "` downloaded. Uploading to Telegram..."
			if err := send(jobCtx, msg); err != nil {
				return err
			}

			notifyEmptyVolume := func(volume int) error {
				linkLogger.Warn().Int("volume", volume).Msg("Volume has no stream-ready tracks")

				return send(jobCtx, fmt.Sprintf("No stream-ready tracks for volume %d.", volume))
			}
			uploadStarted := time.Now()
			linkLogger.Debug().Msg("Uploading link to Telegram")
			if err := up.Upload(
				jobCtx,
				linkLogger,
				td.DownloadsDirFs,
				link,
				notifyEmptyVolume,
			); err != nil {
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					linkLogger.Warn().Dur("elapsed", time.Since(uploadStarted)).Msg("Telegram upload timed out")

					return send(jobCtx, "⌛️ Upload request timed out. You might need to increase the timeout.")
				case errors.Is(err, context.Canceled):
					linkLogger.Info().
						Err(context.Cause(jobCtx)).
						Dur("elapsed", time.Since(uploadStarted)).
						Msg("Telegram upload canceled")
					if errors.Is(context.Cause(jobCtx), ErrJobCanceled) {
						return sendCancellationNotice(jobCtx, send, "⏹️ Upload was canceled.")
					}

					msg := "♿️ Bot is shutting down. Upload was not completed. Try again after bot restart."

					return sendCancellationNotice(jobCtx, send, msg)
				}

				linkLogger.Error().Err(err).Dur("elapsed", time.Since(uploadStarted)).Msg("Telegram upload failed")

				return send(jobCtx, "❌ Failed to upload to Telegram. See logs for details.")
			}

			linkLogger.Info().Dur("elapsed", time.Since(uploadStarted)).Msg("Telegram upload completed")
			msg = "✅ Tidal " + link.Kind.String() + " `" + link.ID + "` was successfully uploaded."
			if err := send(jobCtx, msg); err != nil {
				return err
			}
		}

		logger.Info().Int("link_count", len(links)).Dur("elapsed", time.Since(jobStarted)).Msg("Download job completed")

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
		started := time.Now()
		logger.Trace().Msg("TIDAL login command received")
		defer func() {
			logger.Trace().Dur("elapsed", time.Since(started)).Msg("TIDAL login command exited")
		}()

		if u.EffectiveMessage.Chat.Type != "private" || u.EffectiveMessage.Chat.Id != u.EffectiveSender.Id() {
			logger.Trace().Str("chat_type", u.EffectiveMessage.Chat.Type).Msg("TIDAL login requires a private chat")

			return ext.EndGroups
		}

		sendOpt := &gotgbot.SendMessageOpts{ //nolint:exhaustruct_v5
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true}, //nolint:exhaustruct_v5
			ReplyParameters: &gotgbot.ReplyParameters{ //nolint:exhaustruct_v5
				MessageId: u.EffectiveMessage.MessageId,
			},
		}
		chatID := u.EffectiveMessage.Chat.Id

		send := func(ctx context.Context, msg string) error {
			replyStarted := time.Now()
			logger.Trace().Msg("Sending TIDAL login reply to Telegram")
			if _, err := b.SendMessageWithContext(ctx, chatID, msg, sendOpt); nil != err {
				logger.Trace().
					Dur("elapsed", time.Since(replyStarted)).
					Msg("Telegram rejected or failed to deliver TIDAL login reply")

				return fmt.Errorf("send message: %w", err)
			}

			logger.Trace().Dur("elapsed", time.Since(replyStarted)).Msg("Telegram accepted TIDAL login reply")

			return nil
		}

		if !sem.TryAcquire(1) {
			logger.Trace().Msg("Another TIDAL login is already running")
			msg := "🈵 Another login flow is in progress. Try again later."

			return send(ctx, msg)
		}
		defer sem.Release(1)

		loginCtx, cancelLogin := context.WithCancel(ctx)
		defer cancelLogin()
		logger.Trace().Msg("Starting TIDAL device authorization")
		link, wait, err := td.TryInitiateLoginFlow(loginCtx, logger)
		if nil != err {
			if errors.Is(err, context.DeadlineExceeded) {
				logger.Warn().Dur("elapsed", time.Since(started)).Msg("TIDAL device authorization timed out")
				msg := "⏳ Tidal login request timed out. You might need to increase the timeout."

				return send(ctx, msg)
			}

			if errors.Is(err, context.Canceled) {
				msg := "♿️ Bot is shutting down. Login flow is not completed."
				return sendCancellationNotice(ctx, send, msg)
			}

			logger.Error().Err(err).Msg("failed to initiate login flow")

			return send(ctx, "❌ Failed to initiate login flow. Necessary information is logged.")
		}

		defer func() {
			logger.Trace().Msg("Stopping TIDAL login polling")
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
				"⏳ The link will expire in " + link.ExpiresIn.String() + ".",
				"🔔 You will be notified when the login flow is complete.",
			},
			"\n",
		)
		if err := send(loginCtx, msg); nil != err {
			return err
		}

		logger.Trace().Msg("Waiting for TIDAL device authorization to complete")
		if err := <-wait; nil != err {
			if errors.Is(err, tidal.ErrLoginLinkExpired) {
				logger.Trace().Msg("TIDAL device authorization expired")
				msg := "⏳ Login link expired. You might need to start the login flow again."

				return send(ctx, msg)
			}

			if errors.Is(err, context.Canceled) {
				msg := "♿️ Bot is shutting down. Login flow is not completed."
				return sendCancellationNotice(ctx, send, msg)
			}

			logger.Error().Err(err).Msg("failed to login wait")

			return send(ctx, "❌ Login wait failed due to unexpected error. See logs for details.")
		}

		logger.Trace().Msg("TIDAL device authorization completed")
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
