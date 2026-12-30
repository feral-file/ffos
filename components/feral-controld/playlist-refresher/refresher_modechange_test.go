package refresher_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	refresher "github.com/feral-file/ffos-user/components/feral-controld/playlist-refresher"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/seriesplayback"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// A query's results reach the player after the cast, so a series mode change
// must re-display from what the refresh sent, not from what the cast resolved.
// The handler, the resolver and the refresher are the real ones, wired as
// main.go wires them.
func TestRefresher_SeriesModeChangeKeepsTheQueryResults(t *testing.T) {
	const (
		plain  = `{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","source":"https://media.example/plain"}`
		queryQ = `{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","source":"https://media.example/query"}`
		series = `{"id":"585f79b6-a45f-4c1c-8080-e93a192adcce","source":"https://media.example/series",
			"provenance":{"type":"seriesRegistry","contract":{"chain":"evm","seriesId":387}}}`
		editions = `{"series":{"artworkModel":"multi_unique"},"total":2,"items":[
			{"id":"685f79b6-a45f-4c1c-8080-e93a192adcca","source":"https://media.example/e1"},
			{"id":"685f79b6-a45f-4c1c-8080-e93a192adccb","source":"https://media.example/e2"}]}`
	)
	media := func(names ...string) []string {
		for i := range names {
			names[i] = "https://media.example/" + names[i]
		}
		return names
	}
	for name, tc := range map[string]struct {
		own, results string
		byURL        bool
		early        bool   // the mode changes while the query is still running
		failLater    bool   // the query answers once, then never again
		second       string // what the query answers from its second run on
		catalogDown  bool   // the catalog stops answering before that second run
		replaced     []string
		cast         []string
		refreshed    []string
		changed      []string // nil: the mode change re-displays nothing
		mode         string   // the mode set, "first" by default
	}{
		"series of its own": {own: series, results: queryQ, failLater: true,
			cast: media("e1", "e2"), refreshed: media("e1", "e2", "query"), changed: media("series", "query")},
		"series of its own, by URL": {own: series, results: queryQ, byURL: true, failLater: true,
			cast: media("e1", "e2"), refreshed: media("e1", "e2", "query"), changed: media("series", "query")},
		"series in the results only": {own: plain, results: series, failLater: true,
			cast: media("plain"), refreshed: media("plain", "e1", "e2"), changed: media("plain", "series")},
		"series gone from the results": {own: plain, results: series, second: queryQ, replaced: media("plain", "query"),
			cast: media("plain"), refreshed: media("plain", "e1", "e2")},
		"catalog lost after the results": {own: plain, results: series, second: series, catalogDown: true, replaced: media("plain", "series"),
			cast: media("plain"), refreshed: media("plain", "e1", "e2"), changed: media("plain", "e1", "e2"), mode: "full"},
		"changed before the results": {own: series, results: queryQ, early: true,
			cast: media("e1", "e2"), refreshed: media("series"), changed: media("series", "query")},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			document := `{"dpVersion":"1.1.0","id":"11111111-1111-4111-8111-111111111111","title":"t","items":[` + tc.own + `],
				"dynamicQuery":{"profile":"graphql-v1","endpoint":"https://example.com/graphql",
				"query":"query { items { id source } }","responseMapping":{"itemsPath":"data.items","itemSchema":"dp1/1.0"}}}`
			respond := func(body string) *http.Response {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
			}
			var queries atomic.Int32
			queryStarted, answer := make(chan struct{}, 8), make(chan struct{})
			httpClient := mocks.NewMockHTTPClient(ctrl)
			httpClient.EXPECT().Do(gomock.Any()).DoAndReturn(func(*http.Request) (*http.Response, error) {
				n := queries.Add(1)
				queryStarted <- struct{}{}
				<-answer
				if (tc.failLater && n > 1) || n > 2 {
					return nil, io.ErrUnexpectedEOF
				}
				results := tc.results
				if tc.second != "" && n > 1 {
					results = tc.second
				}
				return respond(`{"data":{"items":[` + results + `]}}`), nil
			}).AnyTimes()
			httpClient.EXPECT().GetContext(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, string) (*http.Response, error) {
				if tc.catalogDown && queries.Load() > 1 {
					return nil, io.ErrUnexpectedEOF
				}
				return respond(editions), nil
			}).AnyTimes()
			httpClient.EXPECT().Get(gomock.Any()).DoAndReturn(func(string) (*http.Response, error) {
				return respond(document), nil
			}).AnyTimes()
			resolver := dp1.New(httpClient, wrapper.NewJSON(), wrapper.NewIO(), zap.NewNop(), false, false)

			host := &fakeHost{sent: make(chan struct{}, 8)}
			polled := make(chan struct{}, 64)
			poller := mocks.NewMockStatusPoller(ctrl)
			poller.EXPECT().ForceRefresh().AnyTimes()
			poller.EXPECT().FetchPlayerStatus(gomock.Any()).DoAndReturn(func(ctx context.Context) (*status.PlayerStatus, error) {
				// Signal after the read: a startup pass still to read would see
				// the cast and spend the query's only answer.
				playing, err := host.status(ctx)
				polled <- struct{}{}
				return playing, err
			}).AnyTimes()
			ticker := mocks.NewMockTicker(ctrl)
			ticker.EXPECT().C().Return(make(chan time.Time)).AnyTimes()
			ticker.EXPECT().Stop().AnyTimes()
			clock := mocks.NewMockClock(ctrl)
			clock.EXPECT().NewTicker(gomock.Any()).Return(ticker).AnyTimes()
			executor := mocks.NewMockExecutor(ctrl)
			executor.EXPECT().ResetStaged().Return(false).AnyTimes()
			scheduler := playlistschedule.NewWithStore(func() *time.Location { return time.UTC }, &memoryStore{}, zap.NewNop())
			modes, err := seriesplayback.Open(filepath.Join(t.TempDir(), "series-playback.json"))
			require.NoError(t, err)

			handler := commandrouter.New(executor, host, resolver, poller, nil, nil, nil, scheduler, wrapper.NewJSON(), zap.NewNop())
			commandrouter.SetSeriesPlayback(handler, modes, zap.NewNop())
			r := refresher.New(ctx, resolver, poller, host, nil, nil, wrapper.NewJSON(), scheduler, clock, zap.NewNop())
			commandrouter.SetPolicyRefresher(handler, r, zap.NewNop())
			currentMode, ok := commandrouter.SeriesPlaybackSource(handler)
			require.True(t, ok)
			refresher.SetSeriesPlaybackSource(r, currentMode, zap.NewNop())
			record, ok := commandrouter.RefreshedPlanRecorder(handler)
			require.True(t, ok)
			refresher.SetRefreshedPlanRecorder(r, record, zap.NewNop())

			wait := func(what string, c <-chan struct{}) {
				t.Helper()
				select {
				case <-c:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for " + what)
				}
			}
			r.Start()
			defer r.Stop()
			wait("the startup pass", polled)

			args := map[string]any{"playlistUrl": "https://example.com/playlist.json"}
			if !tc.byURL {
				var call map[string]any
				require.NoError(t, json.Unmarshal([]byte(document), &call))
				args = map[string]any{"dp1_call": call}
			}
			_, err = handler.Process(ctx, commands.Command{Type: commands.CMD_DISPLAY_PLAYLIST, Arguments: args})
			require.NoError(t, err)
			wait("the cast", host.sent)
			assert.Equal(t, tc.cast, host.sources())

			wait("the query", queryStarted)
			mode := "first"
			if tc.mode != "" {
				mode = tc.mode
			}
			setMode := func() {
				_, err := handler.Process(ctx, commands.Command{
					Type: commands.CMD_SET_SERIES_PLAYBACK, Arguments: map[string]any{"seriesPlayback": mode},
				})
				require.NoError(t, err)
			}
			if tc.early {
				setMode()
				wait("the re-display", host.sent)
				assert.Equal(t, tc.refreshed, host.sources())
				close(answer)
				wait("the results", host.sent)
			} else {
				close(answer)
				wait("the results", host.sent)
				require.Equal(t, tc.refreshed, host.sources())
				// The send is recorded before the refresh pass returns; a pass
				// that polls again has finished it.
				for len(polled) > 0 {
					<-polled
				}
				r.ForceRefresh()
				wait("the next pass", polled)
				if tc.second != "" {
					wait("the second results", host.sent)
					require.Equal(t, tc.replaced, host.sources())
					for len(polled) > 0 {
						<-polled
					}
					r.ForceRefresh()
					wait("the pass after them", polled)
				}
				setMode()
				if tc.changed == nil {
					// Process returns after any re-display it makes.
					assert.Equal(t, tc.replaced, host.sources())
					return
				}
				wait("the re-display", host.sent)
			}
			assert.Equal(t, tc.changed, host.sources())
		})
	}
}
