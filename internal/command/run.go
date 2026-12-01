package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/urfave/cli/v3"
)

const exitUsage = 2

// Run executes the CLI and returns its process exit status.
func Run(args []string) int {
	termination, stopTermination := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stopTermination()
	ctx, stopInterrupt := signal.NotifyContext(termination, os.Interrupt)
	defer stopInterrupt()

	err := newCommand().Run(ctx, args)
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		if status, ok := errors.AsType[cli.ExitCoder](err); ok {
			// urfave/cli uses status 3 for an unknown help topic.
			if status.ExitCode() == 3 {
				return exitUsage
			}

			return status.ExitCode()
		}

		return 1
	}

	if termination.Err() != nil {
		return 128 + int(syscall.SIGTERM)
	}
	if ctx.Err() != nil {
		return 128 + int(syscall.SIGINT)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return 0
}
