package bot

import (
	"context"
	"errors"
	"sync"
)

var ErrJobCanceled = errors.New("bot: job canceled")

// Worker owns the lifetime of the bot's single active job.
type Worker struct {
	mu     sync.Mutex
	cancel context.CancelCauseFunc
}

func (w *Worker) TryAcquireJob(ctx context.Context) (context.Context, func(), bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return nil, nil, false
	}

	ctx, cancel := context.WithCancelCause(ctx)
	w.cancel = cancel
	release := sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		cancel(nil)
		w.cancel = nil
	})

	return ctx, release, true
}

func (w *Worker) CancelJob() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel == nil {
		return false
	}

	w.cancel(ErrJobCanceled)

	return true
}
