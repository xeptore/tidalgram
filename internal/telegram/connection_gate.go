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

// connectionGate spaces out MTProto connection attempts and temporarily stops
// them after Telegram rejects a connection with transport error 429.
type connectionGate struct {
	mu           sync.Mutex
	nextDial     time.Time
	blockedUntil time.Time
	changed      chan struct{}
}

func NewConnectionGate() *connectionGate {
	return &connectionGate{
		changed:      make(chan struct{}),
		mu:           sync.Mutex{},
		nextDial:     time.Time{},
		blockedUntil: time.Time{},
	}
}

func (g *connectionGate) Wait(ctx context.Context) error {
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

func (g *connectionGate) Block() (until time.Time, started bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	if g.blockedUntil.After(now) {
		return g.blockedUntil, false
	}

	g.blockedUntil = now.Add(TransportFloodCooldown)
	close(g.changed)
	g.changed = make(chan struct{})

	return g.blockedUntil, true
}

func (g *connectionGate) IsBlocked() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.blockedUntil.After(time.Now())
}

func IsTransportFlood(err error) bool {
	var protocolErr codec.ProtocolErr

	return errors.As(err, &protocolErr) && protocolErr.Code == codec.CodeTransportFlood
}
