package refresher

import (
	"context"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
)

type fencedPlayer struct{ mocks.CommandSender }

func (fencedPlayer) Fence(context.Context) (*playerlink.Preconditions, error) {
	return &playerlink.Preconditions{Instance: "host", Generation: 3}, nil
}

// After a restart the player holds the cast it saved. With none of its works
// stored nothing is on screen, and nothing would be until they are read.
func TestRestoredCastIsReadBeforeAnythingIsOnScreen(t *testing.T) {
	for name, tc := range map[string]struct {
		selected, presented *status.OccurrenceStatus
		reads               int
	}{
		"nothing on screen yet":     {&status.OccurrenceStatus{ID: "a", Generation: 3}, nil, 1},
		"an earlier cast on screen": {&status.OccurrenceStatus{ID: "a", Generation: 3}, &status.OccurrenceStatus{ID: "z", Generation: 2}, 0},
		"stopped":                   {nil, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			player, poller := mocks.NewMockPlayer(ctrl), mocks.NewMockStatusPoller(ctrl)
			player.EXPECT().Ready().Return(true).AnyTimes() // no Send expected: a status can lack a dated playlist's other days
			items := []dp1playlist.PlaylistItem{{ID: "a", Source: "ipfs://QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi/"}}
			poller.EXPECT().FetchPlayerStatus(gomock.Any()).Return(&status.PlayerStatus{
				Command:  string(commands.CMD_DISPLAY_PLAYLIST),
				Playlist: &dp1.Playlist{Playlist: dp1playlist.Playlist{Items: items}},
				Runtime:  &status.RuntimeStatus{Instance: "host", Generation: 3, Selected: tc.selected, Presented: tc.presented},
			}, nil)
			m := &recordingOnchfs{}
			r := &refresher{context: context.Background(), player: fencedPlayer{mocks.CommandSender{Player: player}}, statusPoller: poller,
				onchfs: m, logger: zaptest.NewLogger(t)}
			require.NoError(t, r.processPlayingPlaylist(false))
			require.Len(t, m.items, tc.reads)
			if tc.reads > 0 {
				require.Equal(t, items, m.items[0])
			}
		})
	}
}
