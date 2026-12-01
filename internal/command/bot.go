package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"
	"github.com/urfave/cli/v3"

	"github.com/xeptore/tidalgram/internal/bot"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/telegram"
	"github.com/xeptore/tidalgram/internal/tidal"
)

func botRun(ctx context.Context, _ *cli.Command, logger zerolog.Logger, conf *config.Config) error {
	td, err := tidal.New(
		logger,
		conf.Bot.CredsDir,
		conf.Bot.DownloadsDir,
		conf.Tidal,
	)
	if nil != err {
		return fmt.Errorf("create tidal client: %w", err)
	}
	defer td.Close()
	logger.Debug().Msg("Tidal client created")

	b, err := bot.New(ctx, logger, conf.Bot)
	if nil != err {
		return fmt.Errorf("create tidalgram bot: %w", err)
	}
	logger.Info().Dict("account", b.Account.ToDict()).Msg("Bot instance created")

	up, err := telegram.NewUploader(ctx, logger, conf.Telegram)
	if nil != err {
		switch {
		case errors.Is(err, telegram.ErrUnauthorized):
			return fmt.Errorf("run tidalgram telegram login before starting the bot: %w", err)
		case errors.Is(err, telegram.ErrPeerNotFound):
			peer := conf.Telegram.Upload.Peer
			return fmt.Errorf(
				"cannot access Telegram %s %d, check the uploader account's access: %w",
				peer.Kind,
				peer.ID,
				err,
			)
		}

		return fmt.Errorf("create telegram uploader: %w", err)
	}
	defer func() {
		if err := up.Close(); nil != err {
			logger.Error().Err(err).Msg("close telegram uploader")
		}
	}()
	logger.Debug().Msg("Telegram uploader created")

	worker := new(bot.Worker)

	b.RegisterHandlers(
		ctx,
		logger,
		conf.Bot,
		td,
		up,
		worker,
	)

	logger.Debug().Msg("Starting Tidalgram bot")
	if err := b.Start(ctx); nil != err {
		return fmt.Errorf("start tidalgram bot: %w", err)
	}
	logger.Info().Msg("Tidalgram bot started and listening for updates")

	<-ctx.Done()
	logger.Warn().Msg("Stopping Tidalgram application")

	if err := b.Stop(ctx); nil != err {
		return fmt.Errorf("stop tidalgram bot: %w", err)
	}
	logger.Info().Msg("Tidalgram bot stopped successfully")

	return nil
}

func botLogout(ctx context.Context, _ *cli.Command, logger zerolog.Logger, conf *config.Config) error {
	b, err := bot.NewAPI(ctx, logger, conf.Bot)
	if nil != err {
		return fmt.Errorf("create tidalgram api bot: %w", err)
	}
	logger.Info().Dict("account", b.Account.ToDict()).Msg("Bot instance created")

	if err := b.Logout(ctx); nil != err {
		return fmt.Errorf("logout tidalgram api bot: %w", err)
	}
	logger.Info().Msg("Bot instance logged out successfully. You can now run the bot locally.")

	return nil
}

func botClose(ctx context.Context, _ *cli.Command, logger zerolog.Logger, conf *config.Config) error {
	b, err := bot.NewAPI(ctx, logger, conf.Bot)
	if nil != err {
		return fmt.Errorf("create tidalgram api bot: %w", err)
	}
	logger.Info().Dict("account", b.Account.ToDict()).Msg("Bot instance created")

	if err := b.Close(ctx); nil != err {
		return fmt.Errorf("close tidalgram api bot: %w", err)
	}
	logger.
		Info().
		Msg("Bot instance closed successfully. You can now move the bot to another local server.")

	return nil
}
