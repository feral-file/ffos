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

	"github.com/feral-file/ffos-user/components/feral-controld/contentpolicy"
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

// DP-1 member names are case-sensitive, so a case variant of a modeled member
// is an unknown one: carried through, and never read as the modeled one.
func TestItemMembersDifferingOnlyInCaseSurviveAReEncode(t *testing.T) {
	const item = `{"source":"https://media.example/a","title":"Known title",
	  "Title":{"future":"keep me"},"SOURCE":"https://media.example/other","Display":[1],"ſource":"folds to source",
	  "futureField":{"future":"keep me"}}`
	doc := `{"dpVersion":"1.0.0","title":"t","items":[` + item + `]}`
	require.NoError(t, dp1.CheckPlayable(zap.NewNop(), "test", []byte(doc)))
	var want map[string]any
	require.NoError(t, json.Unmarshal([]byte(item), &want))

	p := decodePlaylist(t, doc)
	for range 2 {
		require.Equal(t, "Known title", p.Items[0].Title)
		require.Equal(t, "https://media.example/a", p.Items[0].Source)
		got := encodedItems(t, p)[0]
		for name, value := range want {
			assert.Equal(t, value, got[name], name)
		}
		raw, err := json.Marshal(p)
		require.NoError(t, err)
		p = decodePlaylist(t, string(raw))
	}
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

func customFields(t *testing.T, p dp1.Playlist) []any {
	t.Helper()
	got := []any{}
	for _, item := range encodedItems(t, p) {
		got = append(got, item["customField"])
	}
	return got
}

func TestItemsSharingAnIDAndSourceKeepTheirOwnMembers(t *testing.T) {
	playlist := decodePlaylist(t, `{"items":[
	  {"source":"https://example.com/a","title":"one","customField":"first"},
	  {"source":"https://example.com/a","title":"two"},
	  {"source":"https://example.com/a","title":"three","customField":"third"},
	  {"source":"https://example.com/a","title":"one","customField":"fourth"},
	  {"source":"https://example.com/a","title":"same","customField":"same"},
	  {"source":"https://example.com/a","title":"same","customField":"same"}]}`)
	assert.Equal(t, []any{"first", nil, "third", "fourth", "same", "same"}, customFields(t, playlist))

	// Which "one" is left cannot be told, so it gets neither's members.
	filtered := playlist
	filtered.Items = playlist.Items[1:5]
	assert.Equal(t, []any{nil, "third", nil, "same"}, customFields(t, filtered))
}

// Narrowing clears an item's series marker, on the resolved and the unresolved
// path alike, and the content policy then removes items around it.
func TestItemMembersFollowTheirItemThroughNarrowingAndFiltering(t *testing.T) {
	item := func(title, rating, series string) string {
		return `{"id":"` + itemSeriesID + `","source":"https://example.com/a","title":"` + title +
			`","contentRating":"` + rating + `","customField":"` + title + `","seriesPlayback":"first",
			"provenance":{"type":"seriesRegistry","contract":{"chain":"evm","address":"0xabc","seriesId":"` + series + `"}}}`
	}
	body := `{"dpVersion":"1.2.0","id":"` + playlistUUID1 + `","title":"t","items":[` +
		item("removed", "mature", "387") + `,` + item("kept", "general", "388") + `]}`
	for name, artworkModel := range map[string]string{"resolved": "multi_unique", "unresolved": ""} {
		t.Run(name, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			answer := `{}`
			if artworkModel != "" {
				answer = manyEditionsBody(playlistUUID1, 3, artworkModel)
			}
			serveEditions(ts, playlistUUID1, itemSeriesID, answer)
			serveEditions(ts, playlistUUID1, itemSeriesID, answer)
			allowRawItemModeDecode(ts)
			playlist := decodePlaylist(t, body)
			plan := ts.client.ResolveSeriesCastPlan(ts.ctx, playlist, []byte(body), nil, dp1.CAST_PLAYLIST_ITEMS_LIMIT)
			narrowed := playlist
			narrowed.Items = plan.Narrow(nil)
			require.Equal(t, []any{"removed", "kept"}, customFields(t, narrowed))

			filtered, err := contentpolicy.Policy{}.Filter(&narrowed.Playlist, contentpolicy.ContextCurated)
			require.NoError(t, err)
			narrowed.Playlist = *filtered
			require.Len(t, narrowed.Items, 1)
			assert.Equal(t, "kept", narrowed.Items[0].Title)
			assert.Equal(t, []any{"kept"}, customFields(t, narrowed))
		})
	}
}
