package refresher_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	refresher "github.com/feral-file/ffos-user/components/feral-controld/playlist-refresher"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// fakeHost keeps a cast's document the way the native player does: a soft
// refresh replaces the items and nothing else of it.
type fakeHost struct {
	mu   sync.Mutex
	doc  map[string]any
	url  *string
	sent chan struct{}
}

func (h *fakeHost) Ready(context.Context) bool { return true }

func (h *fakeHost) Send(_ context.Context, cmd commands.Command) (interface{}, error) {
	encoded, err := json.Marshal(cmd.Arguments["dp1_call"])
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(encoded, &doc); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if refresh, _ := cmd.Arguments["refresh"].(bool); refresh {
		h.doc["items"] = doc["items"]
	} else {
		h.doc, h.url = doc, nil
		if url, ok := cmd.Arguments["playlistUrl"].(string); ok {
			h.url = &url
		}
	}
	h.mu.Unlock()
	h.sent <- struct{}{}
	return playerOKResponse(), nil
}

func (h *fakeHost) status(context.Context) (*status.PlayerStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.doc == nil {
		return &status.PlayerStatus{}, nil
	}
	encoded, err := json.Marshal(h.doc)
	if err != nil {
		return nil, err
	}
	var playlist dp1.Playlist
	if err := json.Unmarshal(encoded, &playlist); err != nil {
		return nil, err
	}
	return &status.PlayerStatus{
		Command: string(commands.CMD_DISPLAY_PLAYLIST), Playlist: &playlist, PlaylistURL: h.url, ContentContext: "curated",
	}, nil
}

func (h *fakeHost) sources() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, item := range h.doc["items"].([]any) {
		out = append(out, item.(map[string]any)["source"].(string))
	}
	return out
}

type memoryStore struct{ data []byte }

func (m *memoryStore) Load() (*playlistschedule.Source, error) {
	if m.data == nil {
		return nil, nil
	}
	var source playlistschedule.Source
	return &source, json.Unmarshal(m.data, &source)
}
func (m *memoryStore) Save(s playlistschedule.Source) (err error) {
	m.data, err = json.Marshal(s)
	return err
}
func (m *memoryStore) Clear() error { m.data = nil; return nil }

// What the player reports of a dynamic cast is this device's own list. However
// often controld restarts and refreshes, the query's results are in it once.
func TestRefresher_RestartsNeverRepeatTheQueryResults(t *testing.T) {
	const (
		own   = `[{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","source":"https://media.example/static","futureField":1}]`
		query = `"dynamicQuery":{"profile":"graphql-v1","endpoint":"https://example.com/graphql",
			"query":"query { items { id source } }","responseMapping":{"itemsPath":"data.items","itemSchema":"dp1/1.0"}}`
		withID = `"id":"11111111-1111-4111-8111-111111111111",`
	)
	for name, tc := range map[string]struct {
		id, items string
		recast    bool // a series mode change re-displays the list without its query
		lostStore bool
		want      []string
	}{
		"own items, no id":               {items: own, want: []string{"https://media.example/static", "https://media.example/query"}},
		"own items, id":                  {id: withID, items: own, want: []string{"https://media.example/static", "https://media.example/query"}},
		"own items, no id, recast":       {items: own, recast: true, want: []string{"https://media.example/static", "https://media.example/query"}},
		"query only, no id":              {items: `[]`, want: []string{"https://media.example/query"}},
		"query only, id":                 {id: withID, items: `[]`, want: []string{"https://media.example/query"}},
		"own items, source not retained": {items: own, lostStore: true, want: []string{"https://media.example/static"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			httpClient := mocks.NewMockHTTPClient(ctrl)
			httpClient.EXPECT().Do(gomock.Any()).DoAndReturn(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
					`{"data":{"items":[{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","source":"https://media.example/query"}]}}`))}, nil
			}).AnyTimes()
			resolver := dp1.New(httpClient, wrapper.NewJSON(), wrapper.NewIO(), zap.NewNop(), false, true)
			store := &memoryStore{}
			newScheduler := func() playlistschedule.Scheduler {
				return playlistschedule.NewWithStore(func() *time.Location { return time.UTC }, store, zap.NewNop())
			}

			var authored dp1.Playlist
			require.NoError(t, json.Unmarshal([]byte(`{"dpVersion":"1.1.0",`+tc.id+`"title":"t","items":`+tc.items+`,`+query+`}`), &authored))
			cast, _, err := resolver.ProcessDynamicPlaylistForCast(ctx, authored, nil)
			require.NoError(t, err)
			host := &fakeHost{sent: make(chan struct{}, 8)}
			_, err = host.Send(ctx, commands.Command{Arguments: map[string]any{"dp1_call": cast}})
			require.NoError(t, err)
			<-host.sent
			newScheduler().SetRefreshSource(cast.RefreshKey(), playlistschedule.Source{DynamicPlaylist: &authored, ContentContext: "curated"})
			if tc.recast {
				delete(host.doc, "dynamicQuery")
			}
			if tc.lostStore {
				store.data = nil
			}

			for range 2 { // restarts
				poller := mocks.NewMockStatusPoller(ctrl)
				poller.EXPECT().FetchPlayerStatus(gomock.Any()).DoAndReturn(host.status).AnyTimes()
				ticker := mocks.NewMockTicker(ctrl)
				ticker.EXPECT().C().Return(make(chan time.Time)).AnyTimes()
				ticker.EXPECT().Stop().AnyTimes()
				clock := mocks.NewMockClock(ctrl)
				clock.EXPECT().NewTicker(gomock.Any()).Return(ticker).AnyTimes()
				r := refresher.New(ctx, resolver, poller, host, nil, nil, wrapper.NewJSON(), newScheduler(), clock, zap.NewNop())
				r.Start()
				for range 2 { // refreshes
					select {
					case <-host.sent:
					case <-time.After(5 * time.Second):
						t.Fatal("no refresh")
					}
					assert.Equal(t, tc.want, host.sources())
					r.ForceRefresh()
				}
				<-host.sent
				r.Stop()
			}
		})
	}
}
