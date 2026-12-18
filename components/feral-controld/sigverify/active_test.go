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

func TestActive_ReconcileSoft_DifferingIDsBecomeIDOnly(t *testing.T) {
	var a sigverify.Active
	url := "https://example.com/p.json"
	a.Set("old", url, sigverify.StatusValid, at)

	a.ReconcileSoft("new", url, sigverify.StatusInvalid)

	st, ok := a.Lookup(at, "old", url)
	assert.True(t, ok, "while the old document still shows its verdict stands")
	assert.Equal(t, sigverify.StatusValid, st)
	_, ok = a.Lookup(at, "new", url)
	assert.False(t, ok, "once the new document shows, nothing attests for it")
	_, ok = a.Lookup(at, "", url)
	assert.False(t, ok, "a URL-only reply cannot say which document it describes")

	a.Set("fresh", url, sigverify.StatusUnsigned, at)
	st, ok = a.Lookup(at, "", url)
	assert.True(t, ok, "a fresh display request restores the URL fallback")
	assert.Equal(t, sigverify.StatusUnsigned, st)
}

// TestActive_ReconcileSoft_IDOnlyIsSticky: once the slot is id-only, a later
// soft refresh — even one whose verdict equals the stored one — must not
// restore the URL fallback: the differing-verdict document may still show.
func TestActive_ReconcileSoft_IDOnlyIsSticky(t *testing.T) {
	var a sigverify.Active
	url := "https://example.com/p.json"
	a.Set("A", url, sigverify.StatusValid, at)
	a.ReconcileSoft("B", url, sigverify.StatusInvalid) // A→B, verdict changed: id-only
	a.ReconcileSoft("C", url, sigverify.StatusValid)   // B→C accepted, B may still show

	_, ok := a.Lookup(at, "", url)
	assert.False(t, ok, "URL-only reply while B may show: attest nothing")
	_, ok = a.Lookup(at, "C", url)
	assert.False(t, ok)
	st, ok := a.Lookup(at, "A", url)
	assert.True(t, ok, "a reply naming A is still A")
	assert.Equal(t, sigverify.StatusValid, st)

	a.Set("C", url, sigverify.StatusValid, at) // a force display resolves it
	st, ok = a.Lookup(at, "", url)
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusValid, st)
}

// TestActive_FencedPromoter_SkipsPromotionAcrossGenerationBump: a push whose
// accepted reply arrives after the page generation moved was answered by a
// page that is gone; promoting on it would attest for the new page.
// TestActive_ClearCurrentKeepsPending: player-owned replacement (reconnect,
// default playback) drops what controld attested but not the schedule's
// parked verdict, which the reconnect re-push promotes again.
func TestActive_ReconcileSoft_SameStatusRefreshesIdentity(t *testing.T) {
	var a sigverify.Active
	url := "https://example.com/p.json"
	a.Set("", url, sigverify.StatusValid, at)

	a.ReconcileSoft("", url, sigverify.StatusValid)

	st, ok := a.Lookup(at, "", url)
	assert.True(t, ok, "whichever document shows, valid is true of it")
	assert.Equal(t, sigverify.StatusValid, st)
}

func TestActive_ReconcileSoft_ChangedStatusURLOnlyClears(t *testing.T) {
	var a sigverify.Active
	url := "https://example.com/p.json"
	a.Set("", url, sigverify.StatusValid, at)

	a.ReconcileSoft("", url, sigverify.StatusUnsigned)

	_, ok := a.Lookup(at, "", url)
	assert.False(t, ok, "two indistinguishable documents with different verdicts: attest nothing")
}

func TestActive_ReconcileSoft_NoCurrentStaysUnattested(t *testing.T) {
	var a sigverify.Active

	a.ReconcileSoft("id", "https://example.com/p.json", sigverify.StatusValid)

	_, ok := a.Lookup(at, "id", "https://example.com/p.json")
	assert.False(t, ok)
}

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

// TestActive_ReconcileSoftKeepsTheEarlierFence: a soft refresh the host
// accepts at a later generation may keep the outgoing work presented; the
// unchanged verdict is true of both, so the earlier cast's occurrence still
// matches the refreshed identity's verdict.
func TestActive_ReconcileSoftKeepsTheEarlierFence(t *testing.T) {
	var a sigverify.Active
	a.Set("pl-1", "https://example.com/p.json", sigverify.StatusValid, at)
	a.ReconcileSoft("", "https://example.com/p.json", sigverify.StatusValid)

	st, ok := a.Lookup(at, "", "https://example.com/p.json")
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusValid, st)
}
