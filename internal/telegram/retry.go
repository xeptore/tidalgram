package telegram

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/rs/zerolog"
)

const maxRPCAttempts = 5

type retryMiddleware struct {
	logger zerolog.Logger
}

var _ telegram.Middleware = (*retryMiddleware)(nil)

func isRetryableRPCError(err error) bool {
	return tgerr.Is(err,
		"Timedout",
		"No workers running",
		"RPC_CALL_FAIL",
		"RPC_MCGET_FAIL",
		"WORKER_BUSY_TOO_LONG_RETRY",
		"memory limit exit",
	)
}

func (r *retryMiddleware) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		var lastErr error

		for attempt := range maxRPCAttempts {
			if err := ctx.Err(); nil != err {
				return fmt.Errorf("telegram request: %w", err)
			}

			err := next.Invoke(ctx, input, output)
			if nil == err {
				return nil
			}

			lastErr = err
			if !isRetryableRPCError(err) {
				return fmt.Errorf("telegram request: %w", err)
			}

			if attempt+1 == maxRPCAttempts {
				break
			}

			delay := time.Duration(attempt+1) * 250 * time.Millisecond
			r.logger.
				Debug().
				Err(err).
				Int("attempt", attempt+1).
				Dur("delay", delay).
				Msg("Waiting to retry Telegram request")

			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("wait to retry telegram request: %w", ctx.Err())
			case <-timer.C:
			}
		}

		return fmt.Errorf("telegram request retry limit reached after %d attempts: %w", maxRPCAttempts, lastErr)
	}
}
