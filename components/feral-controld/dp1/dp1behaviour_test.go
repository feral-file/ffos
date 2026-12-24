package dp1_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

const staticBesideQuery = `{"dpVersion":"1.0.0","title":"mixed","signatures":[],
"items":[{"id":"385f79b6-a45f-4c1c-8080-e93a192adccc","source":"https://media.example/static",
  "futureField":{"a":1},"seriesPlayback":"all","ffWorkV1":{},"resolvedManifest":{}}],
"dynamicQuery":{"profile":"graphql-v1","endpoint":"https://example.com/graphql",
  "query":"query { items(limit: {{limit}}, offset: {{offset}}) { id source } }",
  "responseMapping":{"itemsPath":"data.items","itemSchema":"dp1/1.0"}}}`

func decodePlaylist(t *testing.T, raw string) dp1.Playlist {
	t.Helper()
	var p dp1.Playlist
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return p
}

func encodedItems(t *testing.T, p dp1.Playlist) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	var doc struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	return doc.Items
}

func TestItemMembersTheSDKDoesNotKnowSurviveAReEncode(t *testing.T) {
	p := decodePlaylist(t, staticBesideQuery)
	item := encodedItems(t, p)[0]
	assert.Equal(t, map[string]any{"a": float64(1)}, item["futureField"])
	assert.Equal(t, "all", item["seriesPlayback"])
	// The device's own members are never taken from a document.
	assert.NotContains(t, item, "ffWorkV1")
	assert.NotContains(t, item, "resolvedManifest")
	// Twice round, as the player's status is decoded and sent again.
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	assert.Contains(t, encodedItems(t, decodePlaylist(t, string(raw)))[0], "futureField")
}

func TestStaticItemsCastAtOnceAndQueryResultsAreAppended(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	// The cast makes no request.
	authored := decodePlaylist(t, staticBesideQuery)
	require.True(t, authored.HasStaticBesideQuery())
	cast, _, err := ts.client.ProcessDynamicPlaylistForCast(ts.ctx, authored, nil)
	require.NoError(t, err)
	require.Len(t, cast.Items, 1)
	// Marked from the first send: a soft refresh never updates the header.
	assert.True(t, cast.QueryAppended())
	assert.False(t, authored.QueryAppended())

	ts.mockHTTP.EXPECT().Do(gomock.Any()).DoAndReturn(func(*http.Request) (*http.Response, error) {
		body := `{"data":{"items":[
			{"id":"485f79b6-a45f-4c1c-8080-e93a192adccd","source":"https://media.example/query"},
			{"id":"585f79b6-a45f-4c1c-8080-e93a192adccc","source":"https://media.example/bad",
			 "override":{"display":{"margin":"2em"}}}]}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	full, err := ts.client.HydrateDynamicPlaylist(ts.ctx, authored)
	require.NoError(t, err)
	require.Len(t, full.Items, 2)
	assert.Equal(t, "https://media.example/static", full.Items[0].Source)
	assert.Equal(t, "https://media.example/query", full.Items[1].Source)
	assert.True(t, full.QueryAppended())
	// All three name the same authored document.
	assert.NotEmpty(t, authored.RefreshKey())
	assert.Equal(t, authored.RefreshKey(), cast.RefreshKey())
	assert.Equal(t, authored.RefreshKey(), full.RefreshKey())

	// What the player reports back is not appended to again: no request.
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	again, err := ts.client.HydrateDynamicPlaylist(ts.ctx, decodePlaylist(t, string(raw)))
	require.NoError(t, err)
	assert.Len(t, again.Items, 2)
}

func TestAnUnknownMarginUnitIsRefused(t *testing.T) {
	doc := func(member string) []byte {
		return []byte(`{"dpVersion":"1.0.0","title":"m","items":[{"source":"https://media.example/a",` + member + `}]}`)
	}
	for _, member := range []string{
		`"display":{"margin":"2em"}`,
		`"override":{"display":{"margin":"2em"}}`,
		`"override":{"display":{"margin":"1px 2px"}}`,
		`"inlineManifest":{"refVersion":"1.0.0","id":"x","created":"2025-01-01T00:00:00Z","controls":{"display":{"margin":"2em"}}}`,
	} {
		assert.Error(t, dp1.CheckPlayable(zap.NewNop(), "test", doc(member)), member)
	}
	assert.NoError(t, dp1.CheckPlayable(zap.NewNop(), "test", doc(`"override":{"display":{"margin":"2vw"}}`)))
}

func TestItemsSharingAnIDAndSourceKeepTheirOwnMembers(t *testing.T) {
	const doc = `{"items":[
	  {"source":"https://example.com/a","title":"one","customField":"first"},
	  {"source":"https://example.com/a","title":"two"},
	  {"source":"https://example.com/a","title":"three","customField":"third"},
	  {"source":"https://example.com/a","title":"one","customField":"fourth"}]}`
	var playlist dp1.Playlist
	require.NoError(t, json.Unmarshal([]byte(doc), &playlist))

	members := func(p dp1.Playlist) []any {
		encoded, err := json.Marshal(p)
		require.NoError(t, err)
		var out struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(encoded, &out))
		got := []any{}
		for _, item := range out.Items {
			got = append(got, item["customField"])
		}
		return got
	}
	assert.Equal(t, []any{"first", nil, "third", "fourth"}, members(playlist))

	narrowed := playlist
	narrowed.Items = playlist.Items[1:]
	assert.Equal(t, []any{nil, "third"}, members(narrowed)[:2], "filtering keeps the pairing")
}
