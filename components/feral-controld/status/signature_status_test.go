package status

// player_status's controld-owned signatureStatus annotation
// (feral-file/ffos-user#307): filled from the verification lookup when the
// presented occurrence's host cast and the playlist id or URL match, omitted
// otherwise, and stable across polls so it never defeats the notification
// dedupe.

import (
	"context"
	"testing"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

func signatureTestPoller(reply map[string]any, ws *fakeWS) *poller {
	return &poller{
		player: &fakePlayer{

			reply: map[string]any{"message": reply},
		},
		relayer:                 &fakeRelayer{connectedResponses: []bool{true}},
		ws:                      ws,
		json:                    wrapper.NewJSON(),
		logger:                  zap.NewNop(),
		lastRelayerStatusHashes: make(map[relayer.NotificationType]string),
		lastWSStatusHashes:      make(map[relayer.NotificationType]string),
	}
}

// presentedAt is the runtime of a status whose presented occurrence the host
// instance host-a selected at generation 4.
func presentedAt() map[string]any {
	return map[string]any{"instance": "host-a", "presented": map[string]any{"id": "occ", "generation": 4}}
}

func sentPlayerStatus(t *testing.T, ws *fakeWS) *PlayerStatus {
	t.Helper()
	payload, ok := ws.lastPayload.(map[string]any)
	if !ok {
		t.Fatalf("expected websocket payload map, got %T", ws.lastPayload)
	}
	message, ok := payload["message"].(*PlayerStatus)
	if !ok {
		t.Fatalf("expected payload message to be *PlayerStatus, got %T", payload["message"])
	}
	return message
}

func TestPollPlayerStatus_AnnotatesSignatureStatusByPlaylistID(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":          true,
		"castCommand": "displayPlaylist",
		"index":       0,
		"playlist":    map[string]any{"id": "pl-1", "items": []any{}},
		"runtime":     presentedAt(),
	}, ws)
	var askedID, askedURL, askedInstance string
	var askedGeneration uint64
	p.SetVerificationLookup(func(instance string, generation uint64, id, url string) (string, bool) {
		askedInstance, askedGeneration, askedID, askedURL = instance, generation, id, url
		if id == "pl-1" {
			return "invalid", true
		}
		return "", false
	})

	p.pollPlayerStatus(context.Background())

	if askedInstance != "host-a" || askedGeneration != 4 || askedID != "pl-1" || askedURL != "" {
		t.Fatalf("lookup asked with instance=%q generation=%d id=%q url=%q", askedInstance, askedGeneration, askedID, askedURL)
	}
	got := sentPlayerStatus(t, ws)
	if got.SignatureStatus == nil || *got.SignatureStatus != "invalid" {
		t.Fatalf("expected signatureStatus invalid, got %v", got.SignatureStatus)
	}
}

func TestPollPlayerStatus_AnnotatesSignatureStatusByURL(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":          true,
		"castCommand": "displayPlaylist",
		"index":       0,
		"playlistURL": "https://feed.example/p.json",
		"runtime":     presentedAt(),
	}, ws)
	p.SetVerificationLookup(func(_ string, _ uint64, _, url string) (string, bool) {
		if url == "https://feed.example/p.json" {
			return "valid", true
		}
		return "", false
	})

	p.pollPlayerStatus(context.Background())

	got := sentPlayerStatus(t, ws)
	if got.SignatureStatus == nil || *got.SignatureStatus != "valid" {
		t.Fatalf("expected signatureStatus valid, got %v", got.SignatureStatus)
	}
}

// TestPollPlayerStatus_OmitsSignatureStatusOnLookupMiss: the player-fetched
// default playlist, or anything controld did not verify, carries no field —
// never a guessed one.
func TestPollPlayerStatus_OmitsSignatureStatusOnLookupMiss(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":          true,
		"castCommand": "displayDefaultPlaylist",
		"index":       0,
		"playlist":    map[string]any{"id": "default", "items": []any{}},
		"runtime":     presentedAt(),
	}, ws)
	p.SetVerificationLookup(func(string, uint64, string, string) (string, bool) { return "", false })

	p.pollPlayerStatus(context.Background())

	if got := sentPlayerStatus(t, ws); got.SignatureStatus != nil {
		t.Fatalf("expected no signatureStatus on a miss, got %q", *got.SignatureStatus)
	}
}

func TestPollPlayerStatus_NoLookupWired_OmitsSignatureStatus(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":       true,
		"index":    0,
		"playlist": map[string]any{"id": "pl-1", "items": []any{}},
	}, ws)

	p.pollPlayerStatus(context.Background())

	if got := sentPlayerStatus(t, ws); got.SignatureStatus != nil {
		t.Fatalf("expected no signatureStatus without a lookup, got %q", *got.SignatureStatus)
	}
}

// TestPollPlayerStatus_DropsPlayerSuppliedSignatureStatus: the field is
// controld-owned. A value the player put in its reply must not survive, on a
// lookup miss or when no lookup is wired.
func TestPollPlayerStatus_DropsPlayerSuppliedSignatureStatus(t *testing.T) {
	for _, wired := range []bool{false, true} {
		ws := &fakeWS{}
		p := signatureTestPoller(map[string]any{
			"ok":              true,
			"index":           0,
			"signatureStatus": "valid",
			"playlist":        map[string]any{"id": "spoofed", "items": []any{}},
		}, ws)
		if wired {
			p.SetVerificationLookup(func(string, uint64, string, string) (string, bool) { return "", false })
		}

		p.pollPlayerStatus(context.Background())

		if got := sentPlayerStatus(t, ws); got.SignatureStatus != nil {
			t.Fatalf("wired=%v: player-supplied signatureStatus leaked: %q", wired, *got.SignatureStatus)
		}
	}
}

// TestPollPlayerStatus_SignatureStatusDoesNotDefeatDedupe: a stable verdict
// on an unchanged reply must hash identically, so the second poll sends
// nothing — the annotation must never turn every poll into a notification.
func TestPollPlayerStatus_SignatureStatusDoesNotDefeatDedupe(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":       true,
		"index":    0,
		"playlist": map[string]any{"id": "pl-1", "items": []any{}},
		"runtime":  presentedAt(),
	}, ws)
	p.SetVerificationLookup(func(string, uint64, string, string) (string, bool) { return "unsigned", true })

	p.pollPlayerStatus(context.Background())
	p.pollPlayerStatus(context.Background())

	if ws.sendAllCalls != 1 {
		t.Fatalf("expected one websocket send across two identical polls, got %d", ws.sendAllCalls)
	}
}

// TestPollPlayerStatus_NothingPresentedOmitsSignatureStatus: a cast still
// loading (or waiting for its source) has no presented occurrence to attribute
// a verdict to, so the lookup is not even asked.
func TestPollPlayerStatus_NothingPresentedOmitsSignatureStatus(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":       true,
		"index":    0,
		"playlist": map[string]any{"id": "pl-1", "items": []any{}},
		"runtime":  map[string]any{"instance": "host-a"},
	}, ws)
	p.SetVerificationLookup(func(string, uint64, string, string) (string, bool) {
		t.Fatal("lookup asked without a presented occurrence")
		return "", false
	})

	p.pollPlayerStatus(context.Background())

	if got := sentPlayerStatus(t, ws); got.SignatureStatus != nil {
		t.Fatalf("expected no signatureStatus, got %q", *got.SignatureStatus)
	}
}
