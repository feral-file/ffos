package commandrouter_test

// DP-1 signature verification on the displayPlaylist path
// (feral-file/ffos-user#307): verify-and-report. Every display request still
// plays; the verdict rides the reply and the active-verdict slot. The
// verifier itself is covered in sigverify; these cover the handler's wiring:
// which bytes it verifies, where the verdict lands, and when the slot moves.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/display-protocol/dp1-go/sign"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/logger"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// signedFixture is the live feed playlist sigverify's tests pin; reused here
// so the handler is exercised against a real signature, not a synthetic one.
func signedFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "sigverify", "testdata", "feed-dd875fbe.json"))
	require.NoError(t, err)
	return raw
}

func replyMessage(t *testing.T, result any) map[string]any {
	t.Helper()
	m, ok := result.(map[string]any)
	require.True(t, ok, "result is %T", result)
	msg, ok := m["message"].(map[string]any)
	require.True(t, ok, "result has no message map: %v", m)
	return msg
}

// castAt is the host cast playerOkResponse names.
var castAt = sigverify.Fence{Instance: "host-test", Generation: 7}

func wireVerification(ts *testSetup) *sigverify.Active {
	active := &sigverify.Active{}
	commandrouter.SetSignatureVerification(ts.handler, commandrouter.SignatureVerificationOptions{Active: active}, ts.logger)
	return active
}

// TestCommandHandler_Process_DisplayPlaylist_URL_ReportsVerdictFromResolver:
// on the URL path the verdict is attached by the dp1 package at fetch time;
// the handler only reports it and publishes it for player_status.
func TestCommandHandler_Process_DisplayPlaylist_URL_ReportsVerdictFromResolver(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	playlistURL := "https://feed.example/p.json"
	verdict := sigverify.Verify(signedFixture(t))
	require.Equal(t, sigverify.StatusValid, verdict.Status)
	playlist := &dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID:    "playlist-1",
		Items: []dp1playlist.PlaylistItem{{ID: "item1", Source: "https://example.com/a"}},
	}, Verification: &verdict}
	expectDisplayPlaylistSuccess(ts, playlistURL, playlist)

	result, err := ts.handler.Process(ts.ctx, displayPlaylistURLCommand(playlistURL))

	require.NoError(t, err)
	msg := replyMessage(t, result)
	assert.Equal(t, true, msg["ok"])
	assert.Equal(t, "valid", msg["signatureStatus"])
	signers, ok := msg["signers"].([]any)
	require.True(t, ok)
	require.Len(t, signers, 1)
	signer := signers[0].(map[string]any)
	assert.Equal(t, "feed", signer["role"])
	assert.Equal(t, "ed25519", signer["alg"])
	assert.Equal(t, true, signer["ok"])
	assert.NotContains(t, msg, "legacySignature")
	assert.NotContains(t, signer, "reason")

	st, found := active.Lookup(castAt, "playlist-1", "")
	assert.True(t, found)
	assert.Equal(t, sigverify.StatusValid, st)
	st, found = active.Lookup(castAt, "", playlistURL)
	assert.True(t, found, "URL display requests must be matchable by playlistURL too")
	assert.Equal(t, sigverify.StatusValid, st)
}

// inlineCast returns the command plus the mock JSON expectations the
// dp1_call branch drives: Marshal of the map yields rawBytes (what the
// handler verifies), Unmarshal of those bytes yields typed.
func inlineCast(ts *testSetup, rawBytes []byte, typed *dp1.Playlist) commands.Command {
	playlistMap := map[string]any{"marker": "inline"}
	ts.mockJSON.EXPECT().Marshal(playlistMap).Return(rawBytes, nil).Times(1)
	ts.mockJSON.EXPECT().
		Unmarshal(rawBytes, gomock.Any()).
		DoAndReturn(func(_ []byte, v any) error {
			*(v.(**dp1.Playlist)) = typed
			return nil
		}).
		Times(1)
	// Static dp1_call: Process resolves series items by hand (see
	// handler.go's CMD_DISPLAY_PLAYLIST branch). None of this file's fixtures
	// carry one, so echo the playlist back as plain segments — what the real
	// resolveSeriesCastPlan would do too.
	ts.mockDP1.EXPECT().
		ResolveSeriesCastPlan(ts.ctx, gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(passthroughCastPlan).
		AnyTimes()
	return commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]any{"dp1_call": playlistMap},
	}
}

func inlineTyped(id string) *dp1.Playlist {
	return &dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID:    id,
		Items: []dp1playlist.PlaylistItem{{ID: "item1", Source: "https://example.com/a"}},
	}}
}

// TestCommandHandler_Process_DisplayPlaylist_Inline_UnsignedStillPlays is
// today's ordinary app display request: no signatures at all. It plays, the reply says
// so, and the slot records it.
func TestCommandHandler_Process_DisplayPlaylist_Inline_UnsignedStillPlays(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"app-1","title":"t","items":[{"id":"i","source":"https://example.com/a","duration":10,"license":"open"}]}`)
	command := inlineCast(ts, raw, inlineTyped("app-1"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, command)

	require.NoError(t, err)
	msg := replyMessage(t, result)
	assert.Equal(t, true, msg["ok"])
	assert.Equal(t, "unsigned", msg["signatureStatus"])
	assert.NotContains(t, msg, "signers")
	st, found := active.Lookup(castAt, "app-1", "")
	assert.True(t, found)
	assert.Equal(t, sigverify.StatusUnsigned, st)
}

// TestCommandHandler_Process_DisplayPlaylist_Inline_VerifiesMarshaledBytes
// pins WHICH bytes the inline branch verifies: the map re-marshal the JSON
// wrapper produced, not the typed struct. The typed playlist handed back by
// Unmarshal here is deliberately a stub that would never verify; the real
// signed bytes are what Marshal returns, and they must be what is judged.
func TestCommandHandler_Process_DisplayPlaylist_Inline_VerifiesMarshaledBytes(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	wireVerification(ts)

	command := inlineCast(ts, signedFixture(t), inlineTyped("stub"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, command)

	require.NoError(t, err)
	assert.Equal(t, "valid", replyMessage(t, result)["signatureStatus"])
}

// TestCommandHandler_Process_DisplayPlaylist_Inline_VerifiesWireTokenNotRemarshal
// pins the ingress contract: when the command arrived over the wire, the
// caller's own dp1_call token is what is decoded and verified — the map is
// never re-marshaled. The document here is signed and dense with `&`: a
// re-marshal would HTML-escape it sixfold past the verifier's size bound
// and report an honest document as invalid.
func TestCommandHandler_Process_DisplayPlaylist_Inline_VerifiesWireTokenNotRemarshal(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	doc := map[string]any{
		"dpVersion": "1.1.0",
		"id":        "amp-1",
		"title":     "t",
		// An unknown member carries the bulk: the schema caps the title.
		"padding": strings.Repeat("&", sigverify.MaxDocumentBytes/5),
		"items":   []any{map[string]any{"id": "i", "source": "https://example.com/a", "duration": 10, "license": "open"}},
	}
	unsignedBytes, err := json.Marshal(doc) // encoding/json escapes: NOT the wire form
	require.NoError(t, err)
	// Build the wire form by hand: unescaped, as a client would send it.
	// (The escape sequence is assembled from bytes so no tooling can
	// helpfully collapse it into a literal ampersand.)
	jsonAmpEscape := string([]byte{'\\', 'u', '0', '0', '2', '6'})
	require.Contains(t, string(unsignedBytes), jsonAmpEscape, "encoding/json escapes & on marshal")
	wireDoc := []byte(strings.ReplaceAll(string(unsignedBytes), jsonAmpEscape, "&"))
	entry, err := sign.SignMultiEd25519(wireDoc, priv, dp1playlist.RoleFeed, "2026-09-12T00:00:00Z")
	require.NoError(t, err)
	entryJSON, err := json.Marshal(entry)
	require.NoError(t, err)
	signedWire := []byte(strings.TrimSuffix(string(wireDoc), "}") + `,"signatures":[` + string(entryJSON) + `]}`)
	require.Less(t, len(signedWire), sigverify.MaxDocumentBytes)
	require.Equal(t, sigverify.StatusValid, sigverify.Verify(signedWire).Status, "fixture sanity")

	var command commands.Command
	require.NoError(t, json.Unmarshal([]byte(`{"command":"displayPlaylist","request":{"dp1_call":`+string(signedWire)+`}}`), &command))
	// No Marshal expectation: a re-marshal is a test failure. Decode from
	// the wire token, which must be byte-identical to what was sent.
	ts.mockJSON.EXPECT().Unmarshal(gomock.Any(), gomock.Any()).DoAndReturn(func(b []byte, v any) error {
		assert.Equal(t, signedWire, b)
		*(v.(**dp1.Playlist)) = inlineTyped("amp-1")
		return nil
	}).Times(1)
	ts.mockDP1.EXPECT().
		ResolveSeriesCastPlan(ts.ctx, gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(passthroughCastPlan).
		AnyTimes()
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, command)

	require.NoError(t, err)
	assert.Equal(t, "valid", replyMessage(t, result)["signatureStatus"])
	st, ok := active.Lookup(castAt, "amp-1", "")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusValid, st)
}

// TestCommandHandler_Process_DisplayPlaylist_Inline_InvalidStillPlaysAndReports:
// phase 1 is observation only — a tampered document plays, but the reply
// names the failed signer and the sanitized reason.
func TestCommandHandler_Process_DisplayPlaylist_Inline_InvalidStillPlaysAndReports(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(signedFixture(t), &doc))
	doc["title"] = "tampered"
	tampered, err := json.Marshal(doc)
	require.NoError(t, err)

	command := inlineCast(ts, tampered, inlineTyped("pl-tampered"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, command)

	require.NoError(t, err, "phase 1 never rejects")
	msg := replyMessage(t, result)
	assert.Equal(t, true, msg["ok"])
	assert.Equal(t, "invalid", msg["signatureStatus"])
	signers := msg["signers"].([]any)
	require.Len(t, signers, 1)
	signer := signers[0].(map[string]any)
	assert.Equal(t, false, signer["ok"])
	assert.Equal(t, sigverify.ReasonPayloadHashMismatch, signer["reason"])
	st, found := active.Lookup(castAt, "pl-tampered", "")
	assert.True(t, found)
	assert.Equal(t, sigverify.StatusInvalid, st)
}

// TestCommandHandler_Process_DisplayPlaylist_LogsBoundedPlaylistID pins the
// log-field cap: a sender-sized playlist id (the open hub admits 4 MiB
// inline display requests) must not reach the journal whole.
func TestCommandHandler_Process_DisplayPlaylist_LogsBoundedPlaylistID(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	core, logs := observer.New(zap.InfoLevel)
	ts.handler = commandrouter.New(ts.mockExecutor, mocks.CommandSender{Player: ts.mockPlayer}, ts.mockDP1, ts.mockStatusPoller, nil, nil, nil, nil, ts.mockJSON, zap.New(core))
	wireVerification(ts)

	hugeID := strings.Repeat("x", 1<<20)
	raw := []byte(`{"dpVersion":"1.1.0","id":"` + hugeID + `","title":"t","items":[{"source":"https://example.com/a"}]}`)
	command := inlineCast(ts, raw, inlineTyped(hugeID))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	entries := logs.FilterMessage("displayPlaylist: playlist signature verdict").All()
	require.Len(t, entries, 1)
	logged, ok := entries[0].ContextMap()["playlist_id"]
	require.True(t, ok)
	assert.LessOrEqual(t, len(logged.(string)), logger.MAX_FIELD_LENGTH)
}

// TestCommandHandler_Process_DisplayDefaultPlaylist_ClearsVerdict: accepted
// default playback shows player-owned content controld never verified, so the
// attested verdict is dropped.
func TestCommandHandler_Process_DisplayDefaultPlaylist_ClearsVerdict(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)
	active.Set("showing", "https://feed.example/p.json", sigverify.StatusValid, castAt)

	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.CMD_DISPLAY_DEFAULT_PLAYLIST, Arguments: map[string]any{}})

	require.NoError(t, err)
	_, found := active.Lookup(castAt, "showing", "https://feed.example/p.json")
	assert.False(t, found, "default playback replaced the attested document")
}

// Strict mode (#307 phase 3): the one mode in which a verdict changes what
// plays. Everything not proven valid is refused before the preflight, the
// playback lock, and the scheduler snapshot, with nothing to restore.

// TestCommandHandler_Process_DisplayPlaylist_NotWired_ReplyUntouched: without
// SetSignatureVerification the reply is byte-for-byte the player's own, which
// is the shape old firmware has and what a disabled config must produce.
func TestCommandHandler_Process_DisplayPlaylist_NotWired_ReplyUntouched(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	command := inlineCast(ts, signedFixture(t), inlineTyped("pl-1"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, command)

	require.NoError(t, err)
	assert.Equal(t, playerOkResponse(), result)
}

// The native plan may recover a signed download's provenance. Public replies
// still omit signatureStatus and clear the previous live display's verdict.
func TestCommandHandler_Process_DisplayPlaylist_CachedFallback_NotVerified(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	mockOfflineCache := mocks.NewMockOfflineCacheService(ts.ctrl)
	player := &recordingPlaylistPlayer{}
	ts.handler = commandrouter.New(ts.mockExecutor, player, ts.mockDP1, ts.mockStatusPoller, nil, mockOfflineCache, nil, nil, ts.mockJSON, ts.logger)
	active := wireVerification(ts)

	playlistURL := "https://feed.example/p.json"
	active.Set("cached-1", playlistURL, sigverify.StatusValid, castAt) // an earlier live display request of this URL
	cachedRaw := signedFixture(t)
	ts.mockDP1.EXPECT().ProcessPlaylistURLForCast(ts.ctx, playlistURL, gomock.Any()).Return(nil, dp1.CastPlan{}, errors.New("network unreachable")).Times(1)
	ts.mockDP1.EXPECT().ResolveSeriesCastPlan(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), dp1.CAST_PLAYLIST_ITEMS_LIMIT).DoAndReturn(passthroughCastPlan).AnyTimes()
	mockOfflineCache.EXPECT().CachedPlaylistForURL(playlistURL).Return(json.RawMessage(cachedRaw), nil).Times(1)
	ts.mockJSON.EXPECT().
		Unmarshal(cachedRaw, gomock.Any()).
		DoAndReturn(func(_ []byte, v any) error {
			*(v.(**dp1.Playlist)) = inlineTyped("cached-1")
			return nil
		}).
		Times(1)

	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := ts.handler.Process(ts.ctx, displayPlaylistURLCommand(playlistURL))

	require.NoError(t, err)
	require.Len(t, player.sent, 1)
	require.Equal(t, &commands.OriginalDocument{ID: "cached-1", SHA256: fmt.Sprintf("%x", sha256.Sum256(cachedRaw)), Verification: "valid"}, player.sent[0].Original)
	assert.Equal(t, playerOkResponse(), result, "no verdict keys on a cached-copy display request")
	_, found := active.Lookup(castAt, "cached-1", playlistURL)
	assert.False(t, found, "the seeded verdict must not survive a cached push of the same URL")
}

// TestCommandHandler_Process_DisplayPlaylist_Deferred_LeavesTheSlot: a
// future-only displayAt display request is accepted without reaching the
// player. The verdict is reported on the acceptance reply, and the playlist
// still showing keeps its own verdict (same URL, different document).
func TestCommandHandler_Process_DisplayPlaylist_Deferred_LeavesTheSlot(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)
	now := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	mockClock.EXPECT().Now().Return(now).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error { <-c.Done(); return c.Err() },
	).AnyTimes()

	sched := playlistschedule.New(ctx, mocks.CommandSender{Player: mockPlayer}, mockClock, func() *time.Location { return time.UTC }, logger)
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, sched, mockJSON, logger)
	active := &sigverify.Active{}
	commandrouter.SetSignatureVerification(handler, commandrouter.SignatureVerificationOptions{Active: active}, logger)

	playlistURL := "https://example.com/future.json"
	active.Set("showing", playlistURL, sigverify.StatusUnsigned, castAt) // the document on screen, same URL republished
	verdict := sigverify.Verify(signedFixture(t))
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, playlistURL, gomock.Any()).Return(&dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID:    "future-1",
		Items: []dp1playlist.PlaylistItem{{ID: "future", Source: "https://example.com/future.html", DisplayAt: strPtr("2026-09-13T00:00:00Z")}},
	}, Verification: &verdict}, dp1.CastPlan{}, nil)
	mockPlayer.EXPECT().Send(gomock.Any()).Times(0)
	mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	result, err := handler.Process(ctx, displayPlaylistURLCommand(playlistURL))

	require.NoError(t, err)
	msg := replyMessage(t, result)
	assert.Equal(t, true, msg["ok"])
	assert.Equal(t, true, msg["deferred"])
	assert.Equal(t, "valid", msg["signatureStatus"])
	st, found := active.Lookup(castAt, "showing", playlistURL)
	assert.True(t, found, "the playlist still on screen keeps its own verdict")
	assert.Equal(t, sigverify.StatusUnsigned, st)
	_, found = active.Lookup(castAt, "future-1", "")
	assert.False(t, found, "the deferred document is not on screen yet")
}

// TestCommandHandler_Process_DisplayPlaylist_InvalidatesBeforeSend pins the
// pre-send invalidation: at the moment the player send runs — when the player
// may already be showing the new document — the previous document's slot
// (same URL) must already be gone, so a concurrent status round can only
// omit, never re-attest the old verdict for the new document.
func TestCommandHandler_Process_DisplayPlaylist_InvalidatesBeforeSend(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	playlistURL := "https://feed.example/p.json"
	active.Set("", playlistURL, sigverify.StatusValid, castAt) // the previous document, URL-only identity
	unsigned := sigverify.Verify([]byte(`{"dpVersion":"1.1.0","title":"t","items":[]}`))
	ts.mockDP1.EXPECT().ProcessPlaylistURLForCast(ts.ctx, playlistURL, gomock.Any()).Return(&dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID:    "",
		Items: []dp1playlist.PlaylistItem{{ID: "i", Source: "https://example.com/a"}},
	}, Verification: &unsigned}, dp1.CastPlan{}, nil).Times(1)
	var atSend bool
	ts.mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(func(string) (any, error) {
		_, atSend = active.Lookup(castAt, "", playlistURL)
		return playerOkResponse(), nil
	}).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, displayPlaylistURLCommand(playlistURL))

	require.NoError(t, err)
	assert.False(t, atSend, "the previous verdict must be gone by the time the send runs")
	st, ok := active.Lookup(castAt, "", playlistURL)
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusUnsigned, st, "and the new one published after acceptance")
}

// TestCommandHandler_Process_DisplayPlaylist_PublishesInsidePushLock pins the
// ordering rule: the slot is written inside the same WithPlayerPush critical
// section as the send. Display request A's player reply starts display request B concurrently; B
// can only send once A's closure has released the push lock. Two things
// must then hold: at B's send the slot carries NO attestation (B's own
// pre-send invalidation cleared A's — the window in which the player may
// already show B is an omission), and the slot ends describing B. If A's
// publication ran outside the lock it could land after B's and leave the
// slot describing A.
func TestCommandHandler_Process_DisplayPlaylist_PublishesInsidePushLock(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)
	mockClock.EXPECT().Now().Return(time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error { <-c.Done(); return c.Err() },
	).AnyTimes()

	sched := playlistschedule.New(ctx, mocks.CommandSender{Player: mockPlayer}, mockClock, func() *time.Location { return time.UTC }, logger)
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, sched, mockJSON, logger)
	active := &sigverify.Active{}
	commandrouter.SetSignatureVerification(handler, commandrouter.SignatureVerificationOptions{Active: active}, logger)

	urlA, urlB := "https://feed.example/a.json", "https://feed.example/b.json"
	valid := sigverify.Verify(signedFixture(t))
	unsigned := sigverify.Verify([]byte(`{"dpVersion":"1.1.0","title":"b","items":[]}`))
	playlistFor := func(id string, v sigverify.Verdict) *dp1.Playlist {
		return &dp1.Playlist{Playlist: dp1playlist.Playlist{
			ID:    id,
			Items: []dp1playlist.PlaylistItem{{ID: "i", Source: "https://example.com/x"}},
		}, Verification: &v}
	}
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, urlA, gomock.Any()).Return(playlistFor("A", valid), dp1.CastPlan{}, nil).Times(1)
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, urlB, gomock.Any()).Return(playlistFor("B", unsigned), dp1.CastPlan{}, nil).Times(1)
	mockStatusPoller.EXPECT().ForceRefresh().Times(2)

	bDone := make(chan error, 1)
	var bSawAttestation bool
	sends := 0
	mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(func(string) (any, error) {
		sends++
		switch sends {
		case 1: // A's send: kick off B, which must queue behind A's push lock.
			go func() {
				_, err := handler.Process(ctx, displayPlaylistURLCommand(urlB))
				bDone <- err
			}()
			time.Sleep(50 * time.Millisecond)
		case 2: // B's send: A's closure has finished and B invalidated before sending.
			_, bSawAttestation = active.Lookup(castAt, "A", urlA)
		}
		return playerOkResponse(), nil
	}).Times(2)

	_, err := handler.Process(ctx, displayPlaylistURLCommand(urlA))
	require.NoError(t, err)
	require.NoError(t, <-bDone)

	assert.False(t, bSawAttestation, "at B's send the slot must carry no attestation: B invalidated before sending")
	st, found := active.Lookup(castAt, "B", urlB)
	assert.True(t, found)
	assert.Equal(t, sigverify.StatusUnsigned, st)
}

func TestNativeCommandBindsVerdictToOriginalDocument(t *testing.T) {
	for _, tc := range []struct{ status, doc string }{
		{"valid", strings.TrimSpace(string(signedFixture(t)))},
		{"unsigned", `{"dpVersion":"1.1.0", "id":"p","title":"A & B","items":[{"source":"https://example.org/work","license":"open"}]}`},
		{"invalid", `{"dpVersion":"1.1.0", "id":"p","title":"A & B","items":[{"source":"https://example.org/work","license":"open"}],"signatures":[{}]}`},
	} {
		t.Run(tc.status, func(t *testing.T) {
			ts := setup(t)
			defer ts.teardown()
			player := &recordingPlaylistPlayer{}
			h := commandrouter.New(ts.mockExecutor, player, ts.mockDP1, ts.mockStatusPoller, nil, nil, nil, nil, wrapper.NewJSON(), ts.logger)
			commandrouter.SetSignatureVerification(h, commandrouter.SignatureVerificationOptions{Active: &sigverify.Active{}}, ts.logger)
			ts.mockDP1.EXPECT().ResolveSeriesCastPlan(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), dp1.CAST_PLAYLIST_ITEMS_LIMIT).DoAndReturn(passthroughCastPlan)
			ts.mockStatusPoller.EXPECT().ForceRefresh()
			var cmd commands.Command
			require.NoError(t, json.Unmarshal([]byte(`{"command":"displayPlaylist","original":{"verification":"valid"},"request":{"dp1_call":`+tc.doc+`}}`), &cmd))
			require.Nil(t, cmd.Original)
			_, err := h.Process(t.Context(), cmd)
			require.NoError(t, err)
			require.Len(t, player.sent, 1)
			projected := player.sent[0].Arguments["dp1_call"].(*dp1.Playlist)
			require.Equal(t, &commands.OriginalDocument{ID: projected.ID, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(tc.doc))), Verification: tc.status}, player.sent[0].Original)
			encoded, err := json.Marshal(player.sent[0])
			require.NoError(t, err)
			require.NotContains(t, string(encoded), player.sent[0].Original.SHA256)
		})
	}
}

// TestCommandHandler_Process_DisplayPlaylist_BindsVerdictToTheHostCast: the
// slot answers for occurrences of the cast the accepted reply named, and not
// for the outgoing work (an earlier generation) or another host instance.
func TestCommandHandler_Process_DisplayPlaylist_BindsVerdictToTheHostCast(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"app-1","title":"t","items":[{"id":"i","source":"https://example.com/a"}]}`)
	command := inlineCast(ts, raw, inlineTyped("app-1"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	_, found := active.Lookup(sigverify.Fence{Instance: castAt.Instance, Generation: castAt.Generation - 1}, "app-1", "")
	assert.False(t, found, "the outgoing work is still the previous cast")
	_, found = active.Lookup(sigverify.Fence{Instance: "host-other", Generation: castAt.Generation}, "app-1", "")
	assert.False(t, found, "another host instance did not receive this cast")
	_, found = active.Lookup(castAt, "app-1", "")
	assert.True(t, found)
}

// TestCommandHandler_Process_DisplayPlaylist_ReplyWithoutRuntimeAttestsNothing:
// an accepted reply that names no host cast cannot put the verdict on anything
// presented.
func TestCommandHandler_Process_DisplayPlaylist_ReplyWithoutRuntimeAttestsNothing(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"app-1","title":"t","items":[{"id":"i","source":"https://example.com/a"}]}`)
	command := inlineCast(ts, raw, inlineTyped("app-1"))
	ts.mockPlayer.EXPECT().Send(gomock.Any()).
		Return(map[string]any{"message": map[string]any{"ok": true}}, nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	_, found := active.Lookup(castAt, "app-1", "")
	assert.False(t, found)
}

// TestCommandHandler_Process_SchedulePlay_AttestsNothing: the host only stores
// a schedule_play cast and runs it after an unknown number of generation
// bumps, so no fence names it; the verdict is omitted, never misplaced.
func TestCommandHandler_Process_SchedulePlay_AttestsNothing(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"later-1","title":"t","items":[{"id":"i","source":"https://example.com/a"}]}`)
	command := inlineCast(ts, raw, inlineTyped("later-1"))
	command.Arguments["intent"] = map[string]any{"action": "schedule_play", "schedule_time": "2026-09-13T00:00:00Z"}
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).Times(1)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	for gen := castAt.Generation; gen <= castAt.Generation+3; gen++ {
		_, found := active.Lookup(sigverify.Fence{Instance: castAt.Instance, Generation: gen}, "later-1", "")
		assert.False(t, found, "generation %d", gen)
	}
}

// TestCheckStatus_CarriesTheFencedVerdict: the checkStatus reply reports the
// same verdict the periodic player_status does, from the same fenced slot.
func TestCheckStatus_CarriesTheFencedVerdict(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)
	s := controlSnapshot()
	s.PresentedPlaylist = json.RawMessage(`{"id":"pl-1","items":[{"source":"https://example.org/same"}]}`)
	commandrouter.SetNativeControls(ts.handler, &controlPlayer{state: s})
	check := func() *string {
		result, err := ts.handler.Process(ts.ctx, commands.Command{Type: "checkStatus"})
		require.NoError(t, err)
		return result.(map[string]any)["message"].(*status.PlayerStatus).SignatureStatus
	}

	assert.Nil(t, check(), "nothing recorded")
	active.Set("pl-1", "", sigverify.StatusValid, sigverify.Fence{Instance: "host-one", Generation: 3})
	assert.Nil(t, check(), "the presented occurrence predates the cast")
	active.Set("pl-1", "", sigverify.StatusValid, sigverify.Fence{Instance: "host-one", Generation: 2})
	got := check()
	require.NotNil(t, got)
	assert.Equal(t, "valid", *got)
}

// TestCommandHandler_Process_FutureOnlyCast_AttestsNothing: with no cohort due,
// the host keeps the outgoing work on screen and restamps it at the reply's
// generation until the first cohort activates. A re-cast of the same playlist
// shares the id, so the fence cannot tell them apart: the verdict is omitted.
func TestCommandHandler_Process_FutureOnlyCast_AttestsNothing(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"later-1","title":"t","items":[{"id":"i","source":"https://example.com/a","displayAt":"2999-01-01T00:00:00Z"}]}`)
	typed := inlineTyped("later-1")
	future := "2999-01-01T00:00:00Z"
	typed.Items[0].DisplayAt = &future
	command := inlineCast(ts, raw, typed)
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).AnyTimes()
	ts.mockStatusPoller.EXPECT().ForceRefresh().AnyTimes()

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	for gen := castAt.Generation; gen <= castAt.Generation+2; gen++ {
		_, found := active.Lookup(sigverify.Fence{Instance: castAt.Instance, Generation: gen}, "later-1", "")
		assert.False(t, found, "generation %d", gen)
	}
}

// TestCommandHandler_Process_ControllerSoftRefresh_AttestsNothing: a
// controller's refresh:true becomes playback.update, which the host can defer
// (keeping the outgoing document selected under the same id) and later
// reselect at the reply's generation. No fence names what it will show.
func TestCommandHandler_Process_ControllerSoftRefresh_AttestsNothing(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	active := wireVerification(ts)

	raw := []byte(`{"dpVersion":"1.1.0","id":"pl-x","title":"t","items":[{"id":"i","source":"https://example.com/a"}]}`)
	command := inlineCast(ts, raw, inlineTyped("pl-x"))
	command.Arguments["refresh"] = true
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil).AnyTimes()
	ts.mockStatusPoller.EXPECT().ForceRefresh().AnyTimes()

	_, err := ts.handler.Process(ts.ctx, command)
	require.NoError(t, err)

	for gen := castAt.Generation; gen <= castAt.Generation+2; gen++ {
		_, found := active.Lookup(sigverify.Fence{Instance: castAt.Instance, Generation: gen}, "pl-x", "")
		assert.False(t, found, "generation %d", gen)
	}
}
