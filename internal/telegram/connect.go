package telegram

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/td/telegram"
	"github.com/rs/zerolog"
)

func connect(
	ctx context.Context,
	logger zerolog.Logger,
	c *telegram.Client,
	waiter *floodwait.Waiter,
) (func() error, error) {
	ctx, cancel := context.WithCancel(ctx)

	runDone := make(chan struct{})
	initDone := make(chan struct{})
	var runErr error

	go func() {
		defer close(runDone)
		runErr = waiter.Run(ctx, func(ctx context.Context) error {
			return c.Run(ctx, func(ctx context.Context) error {
				logger.Debug().Msg("Closing initDone channel")
				close(initDone)

				<-ctx.Done()
				if errors.Is(ctx.Err(), context.Canceled) {
					return nil
				}

				return ctx.Err()
			})
		})
	}()

	stopFunc := func() error {
		cancel()
		<-runDone

		return runErr //nolint:wrapcheck // Return the connection error as received on shutdown.
	}

	canceled := func(ctxErr error) error {
		err := fmt.Errorf("start telegram connection: %w", ctxErr)
		if stopErr := stopFunc(); stopErr != nil && !errors.Is(stopErr, ctxErr) {
			return errors.Join(err, fmt.Errorf("stop telegram connection: %w", stopErr))
		}

		return err
	}

	select {
	case <-ctx.Done():
		return nil, canceled(ctx.Err())
	case <-runDone:
		ctxErr := ctx.Err()
		cancel()
		if nil != ctxErr {
			return nil, canceled(ctxErr)
		}
		if nil != runErr {
			return nil, fmt.Errorf("run telegram connection: %w", runErr)
		}

		return nil, errors.New("connection stopped before telegram initialization")
	case <-initDone:
		if err := ctx.Err(); nil != err {
			return nil, canceled(err)
		}

		return stopFunc, nil
	}
}
