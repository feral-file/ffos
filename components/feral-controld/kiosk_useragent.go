package main

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// kioskUserAgent keeps the player's own User-Agent, read from its
// state.get reply (`engine.userAgent`), for the media-health probe
// (mediahealth.Probe.KioskUserAgent): the probe must look like the wall to
// an origin, and some CDNs refuse non-browser clients (bits.raster.art: 403
// to Go's default agent, 200 to the kiosk; office FF1, 2026-11-11). It is
// the player's ACTUAL agent, never a made-up one. The player ships in the
// same image as controld and changes only with a reboot, so one good read
// lasts the daemon's lifetime.
type kioskUserAgent struct {
	player playerCaller
	logger *zap.Logger
	value  atomic.Value // string
}

// playerCaller is the playerlink.Client call the agent read needs.
type playerCaller interface {
	Call(ctx context.Context, method string, params, result any, expected *playerlink.Preconditions) error
}

// kioskUserAgentRetry is the wait between reads until the first success:
// the player may come up after controld.
const kioskUserAgentRetry = 15 * time.Second

func newNativeKioskUserAgent(player playerCaller, logger *zap.Logger) *kioskUserAgent {
	k := &kioskUserAgent{player: player, logger: logger}
	k.value.Store("")
	return k
}

// Get returns the agent read, "" before the first success (the probe then
// keeps the client's default).
func (k *kioskUserAgent) Get() string { return k.value.Load().(string) }

// Run reads the agent until the first success or until ctx ends.
func (k *kioskUserAgent) Run(ctx context.Context) {
	for !k.read(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(kioskUserAgentRetry):
		}
	}
}

func (k *kioskUserAgent) read(ctx context.Context) bool {
	var state struct {
		Engine struct {
			UserAgent string `json:"userAgent"`
		} `json:"engine"`
	}
	if err := k.player.Call(ctx, "state.get", map[string]any{}, &state, nil); err != nil || state.Engine.UserAgent == "" {
		return false
	}
	k.value.Store(state.Engine.UserAgent)
	k.logger.Info("media health: probe sends the player's User-Agent", zap.String("user_agent", state.Engine.UserAgent))
	return true
}
