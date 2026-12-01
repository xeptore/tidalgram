package command

import (
	"context"
	"errors"
	"fmt"
	"syscall"

	"github.com/rs/zerolog"
	"github.com/urfave/cli/v3"

	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/telegram"
)

func telegramLogin(ctx context.Context, cmd *cli.Command, logger zerolog.Logger, conf *config.Config) error {
	if err := telegram.LoginWithTerminal(
		ctx,
		logger,
		conf.Telegram,
		cmd.Root().Reader,
		cmd.Root().Writer,
	); nil != err {
		if errors.Is(err, syscall.ENOTTY) {
			return fmt.Errorf(
				"login requires a terminal (use Docker --interactive --tty or Compose stdin_open and tty): %w",
				err,
			)
		}

		return fmt.Errorf("login to telegram: %w", err)
	}

	return nil
}

func telegramLogout(ctx context.Context, _ *cli.Command, logger zerolog.Logger, conf *config.Config) error {
	if err := telegram.Logout(ctx, logger, conf.Telegram); nil != err {
		return fmt.Errorf("logout from telegram: %w", err)
	}

	logger.Info().Msg("Telegram client logged out successfully")

	return nil
}
