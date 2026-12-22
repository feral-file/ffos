package sigverify_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

// at is the host cast every test publishes and presents at.
var at = sigverify.Fence{Instance: "host-a", Generation: 4}

func TestActive_LookupMissBeforeSet(t *testing.T) {
	var a sigverify.Active

	_, ok := a.Lookup(at, "id", "https://example.com/p.json")

	assert.False(t, ok)
}

func TestActive_MatchesByID(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "", sigverify.StatusInvalid, at)

	st, ok := a.Lookup(at, "pl-1", "")

	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusInvalid, st)
}

// TestActive_DifferentIDsSameURL_Miss pins that the URL never overrides a
// known id: a document republished at the same URL is a different document,
// and its status poll must not receive the earlier one's verdict.
func TestActive_DifferentIDsSameURL_Miss(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "https://example.com/p.json", sigverify.StatusValid, at)

	_, ok := a.Lookup(at, "pl-2", "https://example.com/p.json")

	assert.False(t, ok)
}

// TestActive_URLMatchesWhenEitherSideLacksID: the URL is the fallback
// identity only when an id is missing on one side (URL display requests whose reply
// echoes no playlist.id, or a slot set without one).
func TestActive_URLMatchesWhenEitherSideLacksID(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "https://example.com/p.json", sigverify.StatusValid, at)
	st, ok := a.Lookup(at, "", "https://example.com/p.json")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusValid, st)

	var b sigverify.Active
	b.Set("", "https://example.com/p.json", sigverify.StatusInvalid, at)
	st, ok = b.Lookup(at, "pl-9", "https://example.com/p.json")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusInvalid, st)
}

// TestActive_EmptyKeysNeverMatch pins the miss-over-false-hit rule: a stored
// entry with an empty URL must not match an on-screen playlist that also has
// no URL, or the player-fetched default playlist would inherit a verdict.
func TestActive_EmptyKeysNeverMatch(t *testing.T) {
	var a sigverify.Active
	a.Set("", "", sigverify.StatusValid, at)

	_, ok := a.Lookup(at, "", "")

	assert.False(t, ok)
}

func TestActive_SetReplacesPreviousSlot(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "", sigverify.StatusValid, at)
	a.Set("pl-2", "", sigverify.StatusUnsigned, at)

	_, ok := a.Lookup(at, "pl-1", "")
	assert.False(t, ok)
	st, ok := a.Lookup(at, "pl-2", "")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusUnsigned, st)
}

// Soft-refresh reconciliation: the player may keep the old item on screen
// after accepting a refresh:true push, so the slot must stay honest across
// both phases (feral-file/ffos-user#339 review).

// TestActive_ClearDropsCurrent: a verdict-less push (cached copy) for the
// same URL must not leave the earlier verdict standing.
func TestActive_ClearDropsCurrent(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "https://example.com/p.json", sigverify.StatusValid, at)

	a.Clear()

	_, ok := a.Lookup(at, "pl-1", "https://example.com/p.json")
	assert.False(t, ok)
}

// TestActive_FenceBindsTheVerdictToTheHostCast pins the native trust rule: a
// verdict answers only for an occurrence its own cast (or what the host did
// with it later) presented on the same host instance.
func TestActive_FenceBindsTheVerdictToTheHostCast(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "https://example.com/p.json", sigverify.StatusValid, at)

	st, ok := a.Lookup(at, "pl-1", "")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusValid, st)

	// A displayAt cohort boundary or slot advance: a later generation.
	_, ok = a.Lookup(sigverify.Fence{Instance: at.Instance, Generation: at.Generation + 2}, "pl-1", "")
	assert.True(t, ok)

	// The outgoing work, still on screen while the new cast loads.
	_, ok = a.Lookup(sigverify.Fence{Instance: at.Instance, Generation: at.Generation - 1}, "pl-1", "")
	assert.False(t, ok, "an earlier generation is the previous cast")

	// Another host instance restored its own playlist.
	_, ok = a.Lookup(sigverify.Fence{Instance: "host-b", Generation: at.Generation}, "pl-1", "")
	assert.False(t, ok)
}

// TestActive_ZeroFenceNeverMatches: a reply that named no host cast cannot
// attribute its verdict to anything on screen.
func TestActive_ZeroFenceNeverMatches(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "", sigverify.StatusValid, sigverify.Fence{})

	_, ok := a.Lookup(sigverify.Fence{}, "pl-1", "")
	assert.False(t, ok)
	_, ok = a.Lookup(at, "pl-1", "")
	assert.False(t, ok)
}

// A soft refresh keeps the cast's id on the host, and a later generation can
// still show the outgoing document (deferred update, future-only cohorts,
// then any reselection). A changed verdict is withdrawn and never re-bound.
func TestActive_SoftRefreshWithdrawsAChangedVerdict(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "https://example.com/feed", sigverify.StatusInvalid, at)

	a.ReconcileSoft(sigverify.StatusValid)

	for gen := at.Generation; gen <= at.Generation+2; gen++ {
		_, hit := a.Lookup(sigverify.Fence{Instance: at.Instance, Generation: gen}, "a", "")
		assert.False(t, hit, "generation %d", gen)
	}
}

func TestActive_SoftRefreshKeepsAnUnchangedVerdict(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "", sigverify.StatusValid, at)

	a.ReconcileSoft(sigverify.StatusValid)

	st, hit := a.Lookup(sigverify.Fence{Instance: at.Instance, Generation: at.Generation + 1}, "a", "")
	assert.True(t, hit, "an unchanged verdict is true of either document")
	assert.Equal(t, sigverify.StatusValid, st)
}

func TestActive_SoftRefreshCannotEstablishAnAttestation(t *testing.T) {
	var a sigverify.Active

	a.ReconcileSoft(sigverify.StatusValid)

	_, hit := a.Lookup(at, "a", "")
	assert.False(t, hit)
}
