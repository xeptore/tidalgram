package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/rs/zerolog"
	"github.com/urfave/cli/v3"

	"github.com/xeptore/tidalgram/internal/buildinfo"
	"github.com/xeptore/tidalgram/internal/config"
	"github.com/xeptore/tidalgram/internal/log"
)

func newCommand() *cli.Command {
	//nolint:exhaustruct_v5
	return &cli.Command{
		Name:    "tidalgram",
		Version: buildinfo.Version,
		Metadata: map[string]any{
			"compiled_at": buildinfo.CompileTime,
		},
		Suggest:                    true,
		ArgValidator:               noPositionalArgs,
		OnUsageError:               usageError,
		ExitErrHandler:             func(context.Context, *cli.Command, error) {},
		Usage:                      "Telegram Tidal Downloader",
		EnableShellCompletion:      true,
		ShellCompletionCommandName: "shell-completion",
		AllowExtFlags:              false,
		Flags: []cli.Flag{
			//nolint:exhaustruct_v5
			&cli.StringFlag{
				Name:    "config",
				Usage:   "Config file path",
				Sources: cli.EnvVars("TIDALGRAM_CONFIG"),
			},
		},
		Commands: []*cli.Command{
			{
				Name:         "telegram",
				Usage:        "Telegram commands",
				OnUsageError: usageError,
				Commands: []*cli.Command{
					//nolint:exhaustruct_v5
					{
						Name:         "login",
						Usage:        "Login to Telegram",
						OnUsageError: usageError,
						Action:       withConfig(config.LoadTelegram, telegramLogin),
					},
					{
						Name:         "logout",
						Usage:        "Logout from Telegram",
						OnUsageError: usageError,
						Action:       withConfig(config.LoadTelegram, telegramLogout),
					},
				},
			},
			{
				Name:         "bot",
				Usage:        "Bot commands",
				OnUsageError: usageError,
				Commands: []*cli.Command{
					//nolint:exhaustruct_v5
					{
						Name:         "run",
						Usage:        "Run the bot",
						OnUsageError: usageError,
						Action:       withConfig(config.Load, botRun),
					},
					{
						Name:  "logout",
						Usage: "Logout the bot",
						Description: strings.Join(
							[]string{
								"Execute before you want to move the bot from the cloud Bot API server.",
								"Otherwise there is no guarantee that the bot will receive updates.",
								"After a successful call, you can immediately log in on a local server,",
								"but will not be able to log in back to the cloud Bot API server for 10 minutes.",
							},
							"\n",
						),
						OnUsageError: usageError,
						Action:       withConfig(config.LoadBotAPI, botLogout),
					},
					{
						Name:  "close",
						Usage: "Closes the bot",
						Description: strings.Join(
							[]string{
								"Execute before you want to move the bot from one local server to another.",
								"Errors if execute in the first 10 minutes of the bot being launched.",
							},
							"\n",
						),
						OnUsageError: usageError,
						Action:       withConfig(config.LoadBotAPI, botClose),
					},
				},
			},
		},
	}
}

func noPositionalArgs(_ context.Context, cmd *cli.Command) error {
	if cmd.Name != "help" && cmd.Args().Present() {
		err := cli.Exit(fmt.Sprintf("unexpected argument %q", cmd.Args().First()), exitUsage)
		return fmt.Errorf("%s: %w", cmd.FullName(), err)
	}

	return nil
}

func usageError(_ context.Context, cmd *cli.Command, err error, _ bool) error {
	return fmt.Errorf("%s: %w", cmd.FullName(), cli.Exit(err, exitUsage))
}

func withConfig(
	load func(string) (*config.Config, error),
	action func(context.Context, *cli.Command, zerolog.Logger, *config.Config) error,
) cli.ActionFunc {
	return func(ctx context.Context, cmd *cli.Command) error {
		filename := cmd.String("config")
		if filename == "" && cmd.IsSet("config") {
			return fmt.Errorf("%s: %w", cmd.FullName(), cli.Exit("config path must not be empty", exitUsage))
		}

		conf, err := load(filename)
		if err != nil {
			return fmt.Errorf("load config: %w", err)
		}

		logger, err := log.FromConfigWithWriter(cmd.Root().ErrWriter, conf.Log)
		if err != nil {
			return fmt.Errorf("configure logging: %w", err)
		}
		logger.Debug().Dict("config", conf.ToDict()).Msg("Config loaded")

		return action(
			ctx,
			cmd,
			logger,
			conf,
		)
	}
}
