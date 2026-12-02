package telegram

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gotd/td/proto/codec"
)

const (
	DialInterval           = time.Second
	TransportFloodCooldown = 30 * time.Second
)

// ConnectionGate spaces out MTProto connection attempts and temporarily stops
// them after Telegram rejects a connection with transport error 429. Its zero
// value is ready to use.
type ConnectionGate struct {
	mu           sync.Mutex
	nextDial     time.Time
	blockedUntil time.Time
	changed      chan struct{}
}

func NewConnectionGate() *ConnectionGate {
	return new(ConnectionGate)
}

func (g *ConnectionGate) Wait(ctx context.Context) error {
	for {
		g.mu.Lock()
		if err := ctx.Err(); nil != err {
			g.mu.Unlock()
			return fmt.Errorf("wait for dial: %w", err)
		}
		now := time.Now()
		readyAt := g.nextDial
		if g.blockedUntil.After(readyAt) {
			readyAt = g.blockedUntil
		}
		if !readyAt.After(now) {
			g.nextDial = now.Add(DialInterval)
			g.mu.Unlock()

			return nil
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()

		timer := time.NewTimer(time.Until(readyAt))
		select {
		case <-ctx.Done():
			timer.Stop()

			return fmt.Errorf("%w: next dial at %v", ctx.Err(), readyAt)
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (g *ConnectionGate) Block() (until time.Time, started bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	if g.blockedUntil.After(now) {
		return g.blockedUntil, false
	}

	g.blockedUntil = now.Add(TransportFloodCooldown)
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}

	return g.blockedUntil, true
}

func (g *ConnectionGate) IsBlocked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.blockedUntil.After(time.Now())
}

func IsTransportFlood(err error) bool {
	protocolErr, ok := errors.AsType[codec.ProtocolErr](err)

	return ok && protocolErr.Code == codec.CodeTransportFlood
}
