package refresher

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/contentpolicy"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

type fencedPlayer struct{ mocks.CommandSender }

func (fencedPlayer) Fence(context.Context) (*playerlink.Preconditions, error) {
	return &playerlink.Preconditions{Instance: "host", Generation: 3}, nil
}

// After a restart the player holds the cast it saved. With none of its works
// stored nothing is on screen, and nothing would be until they are read.
func TestRestoredCastIsReadAndRelinkedOnce(t *testing.T) {
	const ipfs = "https://ipfs.io/ipfs/QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi/?fxhash=a"
	for name, tc := range map[string]struct {
		source    string
		presented *status.OccurrenceStatus
		sends     int
		reads     bool
	}{
		"nothing on screen yet":       {ipfs, nil, 1, true},
		"already on screen":           {ipfs, &status.OccurrenceStatus{ID: "a", Generation: 3}, 1, true},
		"an earlier cast on screen":   {ipfs, &status.OccurrenceStatus{ID: "z", Generation: 2}, 0, false},
		"no work the device resolves": {"https://example.test/a", &status.OccurrenceStatus{ID: "a", Generation: 3}, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			player, poller, dp := mocks.NewMockPlayer(ctrl), mocks.NewMockStatusPoller(ctrl), mocks.NewMockDP1(ctrl)
			store, err := contentpolicy.Open(filepath.Join(t.TempDir(), "policy.json"), false)
			require.NoError(t, err)
			index := 0
			poller.EXPECT().FetchPlayerStatus(gomock.Any()).Return(&status.PlayerStatus{
				Command: string(commands.CMD_DISPLAY_PLAYLIST), ContentContext: "curated", Index: &index,
				Playlist: &dp1.Playlist{Playlist: dp1playlist.Playlist{Items: []dp1playlist.PlaylistItem{{ID: "a", Source: tc.source}}}},
				Runtime: &status.RuntimeStatus{Instance: "host", Generation: 3, Presented: tc.presented,
					Selected: &status.OccurrenceStatus{ID: "a", Generation: 3}},
			}, nil).AnyTimes()
			player.EXPECT().Ready().Return(true).AnyTimes()
			var sent []string
			player.EXPECT().Send(gomock.Any()).DoAndReturn(func(payload string) (interface{}, error) {
				sent = append(sent, payload)
				return map[string]interface{}{"message": map[string]interface{}{"ok": true}}, nil
			}).AnyTimes()
			stubPassthroughCastPlan(dp)
			dp.EXPECT().ExpandSeriesItems(gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, p dp1.Playlist, _ int) dp1.Playlist { return p }).AnyTimes()
			replay := mocks.NewMockOfflineCacheKioskReplay(ctrl)
			replay.EXPECT().LockPlayback().AnyTimes()
			replay.EXPECT().UnlockPlayback().AnyTimes()
			replay.EXPECT().MarkPlaybackChanged().AnyTimes()
			replay.EXPECT().SyncPlaylist(gomock.Any(), gomock.Any()).Return(0, nil).AnyTimes()
			m := &recordingOnchfs{}
			r := &refresher{context: context.Background(), player: fencedPlayer{mocks.CommandSender{Player: player}}, statusPoller: poller,
				dp1: dp, json: wrapper.NewJSON(), contentPolicy: store, kioskReplay: replay, onchfs: m, logger: zaptest.NewLogger(t), restored: true}
			for range 3 {
				require.NoError(t, r.processPlayingPlaylist(false))
			}
			require.Len(t, sent, tc.sends)
			for _, s := range sent {
				assert.True(t, strings.Contains(s, `"refresh":true`), "the work on screen is not replaced: %s", s)
			}
			assert.Equal(t, tc.reads, len(m.items) > 0)
		})
	}
}
