package playercontrol

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// brokenSourcesCapability names a player that passes over broken sources.
const brokenSourcesCapability = "brokenSources.v1"

// brokenSourcesInterval bounds how long a verdict reached during playback
// takes to reach the player. A verdict that expires changes the set with no
// store write to announce it, so the set is recomputed, not pushed on events.
const brokenSourcesInterval = 15 * time.Second

// brokenSourceMaxBytes is the player's limit on one entry of
// brokenSources.set. It refuses the whole set over a longer one.
const brokenSourceMaxBytes = 16384

// BrokenSources keeps the player's set of broken sources equal to what this
// device currently holds broken (mediahealth.Service.BrokenSources). The
// player passes those works over without mounting them.
//
// The set covers every source, not one playlist's, so it is right for
// whatever list the player selects next: a queued refresh, a scheduled cast,
// a displayAt cohort. The player keeps it in memory only, so it is sent again
// to every new player instance.
type BrokenSources struct {
	Player Player
	// Current returns the sources in a stable order. nil sends the empty set:
	// with media health off, a player that outlived the previous controld must
	// not keep skipping on that process's verdicts.
	Current func() []string
	Logger  *zap.Logger

	mu sync.Mutex
	// What the player instance named here holds. "" is unknown, which sends.
	instance    string
	sent        []string
	unsupported bool
	// warned is set from the first failed send until one succeeds.
	warned bool
}

// Run keeps the set current until ctx is done.
func (b *BrokenSources) Run(ctx context.Context) {
	ticker := time.NewTicker(brokenSourcesInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.Refresh(ctx)
		}
	}
}

// Refresh reads the player's identity and syncs. It is also the reconcile
// step for a new player instance.
func (b *BrokenSources) Refresh(ctx context.Context) {
	state, err := b.Player.Snapshot(ctx)
	if err == nil {
		err = state.Validate()
	}
	if err != nil {
		b.Logger.Debug("Broken sources not sent: player state unavailable", zap.Error(err))
		return
	}
	b.Sync(ctx, state)
}

// Sync sends the set when the player in state does not hold it yet. A failure
// is never the caller's: playback works without the set, and the next tick
// tries again. The lock is held across the send so that two callers cannot
// deliver an older set after a newer one.
func (b *BrokenSources) Sync(ctx context.Context, state playerlink.Snapshot) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	want := []string{}
	if b.Current != nil {
		// A source too long for the set is played like any other.
		for _, source := range b.Current() {
			if len(source) <= brokenSourceMaxBytes {
				want = append(want, source)
			}
		}
	}
	if b.instance == state.Instance && (b.unsupported || slices.Equal(b.sent, want)) {
		return
	}
	fence := state.Preconditions()
	fence.RequiredCapability = brokenSourcesCapability
	err := b.Player.Call(ctx, "brokenSources.set", map[string]any{"sources": want}, nil, fence)
	var remote *playerlink.RemoteError
	b.instance, b.sent, b.unsupported = state.Instance, want, false
	switch {
	case err == nil:
		b.warned = false
		b.Logger.Info("Broken sources sent to the player", zap.Int("count", len(want)))
	case errors.As(err, &remote) && remote.Code == "unsupported":
		b.unsupported = true
		b.Logger.Info("Player does not skip broken sources")
	case errors.Is(err, playerlink.ErrRequestTooLarge):
		// Nothing was written, and the same set cannot fit later either.
		b.Logger.Warn("Broken sources exceed one player frame; the player keeps its previous set", zap.Int("count", len(want)))
	default:
		b.instance = ""
		level := zap.DebugLevel
		if !b.warned {
			b.warned, level = true, zap.WarnLevel
		}
		b.Logger.Log(level, "Broken sources not sent; retrying", zap.Error(err))
	}
}
