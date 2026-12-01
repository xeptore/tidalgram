package bot_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/xeptore/tidalgram/internal/bot"
)

func TestWorkerOwnsOneJobThroughCancellationAndRelease(t *testing.T) {
	t.Parallel()

	var worker bot.Worker
	if worker.CancelJob() {
		t.Fatal("idle worker reported an active job")
	}
	ctx, release, ok := worker.TryAcquireJob(t.Context())
	if !ok {
		t.Fatal("first job was rejected")
	}
	var calls sync.WaitGroup
	for range 2 {
		calls.Go(func() { worker.CancelJob() })
	}
	calls.Wait()
	if !errors.Is(context.Cause(ctx), bot.ErrJobCanceled) {
		t.Fatalf("unexpected cause: %v", context.Cause(ctx))
	}
	if _, _, ok := worker.TryAcquireJob(t.Context()); ok {
		t.Fatal("canceled job should keep its slot until release")
	}
	release()

	next, finish, ok := worker.TryAcquireJob(t.Context())
	if !ok {
		t.Fatal("next job was rejected")
	}
	release()
	if next.Err() != nil {
		t.Fatal("releasing the previous job canceled its successor")
	}
	finish()
	if !errors.Is(next.Err(), context.Canceled) || worker.CancelJob() {
		t.Fatal("finished job still active")
	}
}
