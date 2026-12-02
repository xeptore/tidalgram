package telegram_test

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gotd/td/proto/codec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xeptore/tidalgram/internal/telegram"
)

func TestConnectionGateCoalescesTransportFloods(t *testing.T) {
	t.Parallel()

	var gate telegram.ConnectionGate
	firstUntil, firstStarted := gate.Block()
	secondUntil, secondStarted := gate.Block()

	assert.True(t, firstStarted)
	assert.False(t, secondStarted)
	assert.Equal(t, firstUntil, secondUntil)
	assert.True(t, gate.IsBlocked())
}

func TestConnectionGateWaitHonorsContext(t *testing.T) {
	t.Parallel()

	gate := telegram.NewConnectionGate()
	gate.Block()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, gate.Wait(ctx), context.Canceled)
}

func TestConnectionGateDoesNotConsumeDialSlotOnCancellation(t *testing.T) {
	t.Parallel()

	gate := telegram.NewConnectionGate()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, gate.Wait(ctx), context.Canceled)

	ctx, cancel = context.WithTimeout(t.Context(), telegram.DialInterval/2)
	defer cancel()
	require.NoError(t, gate.Wait(ctx))
}

func TestIsTransportFlood(t *testing.T) {
	t.Parallel()

	floodErr := fmt.Errorf("read loop: %w", codec.ProtocolErr{Code: codec.CodeTransportFlood})
	assert.True(t, telegram.IsTransportFlood(floodErr))
	assert.False(t, telegram.IsTransportFlood(context.DeadlineExceeded))
}

func TestConnectionGateSpacesDialAttempts(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		gate := telegram.NewConnectionGate()
		require.NoError(t, gate.Wait(t.Context()))

		ctx, cancel := context.WithTimeout(t.Context(), telegram.DialInterval/10)
		defer cancel()
		err := gate.Wait(ctx)

		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestConnectionGateExtendsAnExistingWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var gate telegram.ConnectionGate
		require.NoError(t, gate.Wait(t.Context()))

		done := make(chan error, 1)
		go func() {
			done <- gate.Wait(t.Context())
		}()
		synctest.Wait()

		until, started := gate.Block()
		require.True(t, started)
		require.NoError(t, <-done)
		assert.False(t, time.Now().Before(until))
	})
}
