package devicectl

// The claim-time displayDefaultPlaylist send bypasses commandrouter, so it
// carries its own pre-send invalidation of the signature verdict slot
// (feral-file/ffos-user#307).

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

// TestSendDisplayDefaultPlaylist_InvalidatesVerdictBeforeSend: a stale slot
// that would match the player's default playlist by reused id or URL must be
// gone by the time the send runs.
func TestSendDisplayDefaultPlaylist_InvalidatesVerdictBeforeSend(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	at := sigverify.Fence{Instance: "host-a", Generation: 3}
	active := &sigverify.Active{}
	active.Set("reused-id", "https://feed.example/p.json", sigverify.StatusValid, at)

	mockPlayer := mocks.NewMockPlayer(ctrl)
	var attestedAtSend bool
	mockPlayer.EXPECT().
		Send(gomock.Any()).
		DoAndReturn(func(string) (interface{}, error) {
			_, attestedAtSend = active.Lookup(at, "reused-id", "https://feed.example/p.json")
			return map[string]any{"message": map[string]any{"ok": true}}, nil
		}).
		Times(1)

	pushed := 0
	e := &executor{logger: zap.NewNop(), player: mocks.CommandSender{Player: mockPlayer}}
	e.setWithPlayerPush(func(fn func()) { pushed++; fn() })
	SetVerdictInvalidator(e, active.Clear, zap.NewNop())

	require.NoError(t, e.sendDisplayDefaultPlaylist(context.Background()))

	assert.Equal(t, 1, pushed, "the send runs inside the push section")
	assert.False(t, attestedAtSend, "the stale verdict must be gone before the send")
}

func TestSetVerdictInvalidator_ForeignExecutorIsLeftAlone(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	assert.NotPanics(t, func() {
		SetVerdictInvalidator(mocks.NewMockExecutor(ctrl), func() {}, zap.NewNop())
	})
}
