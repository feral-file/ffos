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

// TestActive_PendingIsNotLookedUpUntilPromoted: a deferred request's verdict
// must not describe the playlist still on screen, even when both share the
// URL — only a promotion (the cutover push) moves it into current.
// TestActive_FreshCastDropsPending: a new display request replaces the schedule, so a
// verdict parked by an earlier deferred display request must never be promoted later.
// TestActive_UnverifiedPendingClearsOnPromote: a scheduled document without
// a verdict (cached copy) must not inherit the previous document's verdict
// when its cohort reaches the screen — promotion clears current. Until the
// cutover the showing document keeps its own.
// TestActive_RestagedPendingReplacesEarlierPending: a future-only refresh
// that replaces the schedule restages pending, so the cutover promotes the
// document the schedule actually holds, not the one first deferred.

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

// The native host keeps the cast's id and URL across a soft refresh and moves
// what it shows onto the new generation, so the refreshed verdict is bound to
// the cast's identity at the reply's generation (feral-display playback.update).
func TestActive_SoftRefreshBindsNewVerdictToCastIdentityAtNewGeneration(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "https://example.com/feed", sigverify.StatusValid, at)

	prior, ok := a.BeginSoft(sigverify.StatusUnsigned)
	assert.True(t, ok)
	// In flight: the new items may land before the reply, so the old verdict
	// must not answer for the cast's id meanwhile.
	_, hit := a.Lookup(sigverify.Fence{Instance: "host-a", Generation: 5}, "a", "")
	assert.False(t, hit, "a changed verdict is withdrawn while the soft refresh is in flight")

	a.FinishSoft(prior, sigverify.StatusUnsigned, sigverify.Fence{Instance: "host-a", Generation: 5})

	st, hit := a.Lookup(sigverify.Fence{Instance: "host-a", Generation: 5}, "a", "")
	assert.True(t, hit, "the host still reports the cast's id for the refreshed items")
	assert.Equal(t, sigverify.StatusUnsigned, st)
	_, hit = a.Lookup(at, "a", "")
	assert.False(t, hit, "an occurrence from before the refresh (deferred update) is not attested")
}

func TestActive_SoftRefreshSameVerdictKeepsAnswering(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "", sigverify.StatusValid, at)

	prior, ok := a.BeginSoft(sigverify.StatusValid)
	assert.True(t, ok)
	st, hit := a.Lookup(at, "a", "")
	assert.True(t, hit, "an unchanged verdict is true of either document")
	assert.Equal(t, sigverify.StatusValid, st)

	a.FinishSoft(prior, sigverify.StatusValid, sigverify.Fence{Instance: "host-a", Generation: 5})
	_, hit = a.Lookup(sigverify.Fence{Instance: "host-a", Generation: 5}, "a", "")
	assert.True(t, hit)
}

// Identical items: the host does not advance the generation and keeps the
// document and its signatures, so the attested verdict still describes it.
func TestActive_SoftRefreshWithoutGenerationChangeKeepsPrior(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "", sigverify.StatusValid, at)

	prior, _ := a.BeginSoft(sigverify.StatusUnsigned)
	a.FinishSoft(prior, sigverify.StatusUnsigned, at)

	st, hit := a.Lookup(at, "a", "")
	assert.True(t, hit)
	assert.Equal(t, sigverify.StatusValid, st)
}

func TestActive_SoftRefreshOnAnotherInstanceClears(t *testing.T) {
	var a sigverify.Active
	a.Set("a", "", sigverify.StatusValid, at)

	prior, _ := a.BeginSoft(sigverify.StatusValid)
	a.FinishSoft(prior, sigverify.StatusValid, sigverify.Fence{Instance: "host-b", Generation: 1})

	_, hit := a.Lookup(sigverify.Fence{Instance: "host-b", Generation: 1}, "a", "")
	assert.False(t, hit)
}

func TestActive_SoftRefreshCannotEstablishAFirstAttestation(t *testing.T) {
	var a sigverify.Active

	_, ok := a.BeginSoft(sigverify.StatusValid)

	assert.False(t, ok)
}
