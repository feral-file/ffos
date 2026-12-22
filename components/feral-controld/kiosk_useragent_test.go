package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

type fakeStatePlayer struct {
	calls int
	reply func(call int) (string, error)
}

func (f *fakeStatePlayer) Call(_ context.Context, method string, _, result any, _ *playerlink.Preconditions) error {
	f.calls++
	if method != "state.get" {
		return errors.New("unexpected method " + method)
	}
	raw, err := f.reply(f.calls)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), result)
}

func TestKioskUserAgent_ReadsThePlayersOwnAgentOnce(t *testing.T) {
	const ua = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
	player := &fakeStatePlayer{reply: func(int) (string, error) {
		return `{"engine":{"userAgent":"` + ua + `"}}`, nil
	}}
	k := newNativeKioskUserAgent(player, zap.NewNop())
	assert.Empty(t, k.Get(), "unknown before the first read")

	done := make(chan struct{})
	go func() { k.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run kept going after a good read")
	}
	assert.Equal(t, ua, k.Get())
	assert.Equal(t, 1, player.calls)
}

func TestKioskUserAgent_AFailedReadKeepsNothing(t *testing.T) {
	player := &fakeStatePlayer{reply: func(call int) (string, error) {
		if call == 1 {
			return "", errors.New("player not up")
		}
		return `{"engine":{}}`, nil
	}}
	k := newNativeKioskUserAgent(player, zap.NewNop())
	assert.False(t, k.read(context.Background()))
	assert.False(t, k.read(context.Background()), "an empty agent is not a read")
	assert.Empty(t, k.Get())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	k.Run(ctx) // returns once ctx has ended, without waiting out the retry
}
