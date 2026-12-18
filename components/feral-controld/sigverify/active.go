package sigverify

import "sync"

// Active remembers the signature verdict of the playlist on screen, so the
// status poller can annotate player_status with a signatureStatus for it.
// One slot, no history: the verdict of the playlist last pushed to the player
// and accepted, with the host cast (Fence) the accepted reply named. Set by a
// display request or refresher re-push that reached the player, inside the
// player-push critical section so it is ordered against every other push. A
// push that reached the screen WITHOUT a verdict (the offline cached-copy
// fallback) clears it: a previous request's verdict must never keep standing
// for bytes nobody verified, and both share the URL.
//
// Lookup answers only for an occurrence the recorded cast presented (see
// Fence), and then by identity: the playlist id when both the status and the
// slot carry one — two documents republished at the same URL have different
// ids, and the URL must not attribute one's verdict to the other. The URL is
// consulted only when either side lacks an id. A miss means "controld did not
// verify what is on screen" — the player-fetched default playlist, the
// cached-copy fallback, a host-restored playlist, the outgoing work while the
// new cast loads — and the poller omits the field rather than guess. Omission
// is always the safe direction: it can never assert a verdict for a document
// other than the one it was computed on. The native host owns displayAt and
// applies cohorts of the document controld sent, so no verdict waits for a
// controld cutover.
type Active struct {
	mu      sync.Mutex
	current slot
}

type slot struct {
	set    bool
	id     string
	url    string
	status Status
	// idOnly disables the URL fallback on current: two documents with
	// different verdicts share this URL (a soft refresh replaced one with
	// the other), so only a reply naming the id can be attributed. Cleared
	// by the next Set.
	idOnly bool
	// at is the native host cast that put this document on screen. A slot
	// without one never matches: only a host reply proves where it landed.
	at Fence
}

// Fence identifies a native host cast: the host instance and the selection
// generation its accepted reply carried. An occurrence presented by that
// instance at this generation or later belongs to the cast or to what the
// host did with it afterwards (a displayAt cohort boundary, a slot advance);
// an occurrence from an earlier generation is the outgoing document, still on
// screen while the new one loads. Controld publishes or clears the slot for
// every cast it sends, and a new instance clears it (Clear), so a later
// generation is never a document controld did not see.
type Fence struct {
	Instance   string
	Generation uint64
}

func (f Fence) admits(at Fence) bool {
	return f.Instance != "" && at.Instance == f.Instance && at.Generation >= f.Generation
}

func (s slot) matches(id, url string) bool {
	if !s.set {
		return false
	}
	// Both sides know the id: it decides, and a mismatch is a miss even on
	// the same URL (a republished document is a different document).
	if id != "" && s.id != "" {
		return id == s.id
	}
	if s.idOnly {
		return false
	}
	// Empty keys never match, so an on-screen playlist with neither an id
	// nor a URL is a miss rather than a false hit on an empty stored key.
	return url != "" && url == s.url
}

// Set records the verdict of a playlist that just reached the player at the
// host cast at.
func (a *Active) Set(id, url string, status Status, at Fence) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.current = slot{set: true, id: id, url: url, status: status, at: at}
}

// Clear records that controld can no longer vouch for what is on screen: a
// playlist WITHOUT a verdict reached the player, player-owned content replaced
// what controld last pushed (a new host instance, an accepted
// displayDefaultPlaylist), or a push is about to land.
func (a *Active) Clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.current = slot{}
}

// ReconcileSoft records the outcome of a SOFT refresh (refresh:true): the
// player accepted the document but may keep the current item on screen
// until it ends, so acceptance alone does not prove the new document is
// showing. Three cases, each honest about that ambiguity:
//
//   - the verdict is unchanged: current is refreshed to the new identity.
//     Whichever document is showing, the status reported is true of it.
//   - both documents carry ids, they differ, and the verdict changed:
//     current keeps the old document's verdict but becomes id-only. A reply
//     naming the old id is a hit while it still shows and one naming the new
//     id is a miss; a URL-only reply — which cannot say which document it
//     describes — is a miss too. Id-only is sticky: later soft refreshes
//     leave the slot untouched, however their verdicts compare, because the
//     ambiguity they would resolve against is still on screen. Only Set
//     (force-display) or a clear ends it.
//   - identity cannot separate them (URL-only, or same id) and the verdict
//     changed: current is cleared. Nothing may attest a status that is true
//     of only one of two documents the poller cannot tell apart.
func (a *Active) ReconcileSoft(id, url string, status Status) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.current.set {
		// Nothing was attested; a soft refresh cannot establish a first
		// attestation either (the old, unattested document may still show).
		return
	}
	if a.current.idOnly {
		// Already unresolved: two documents with different verdicts may be
		// on screen, and another acceptance does not say which. Only a
		// force-display or player-owned replacement resolves it.
		return
	}
	if a.current.status == status {
		// The fence stays at the earlier cast: the outgoing document may still
		// be the one presented, and the status is true of it as well.
		a.current = slot{set: true, id: id, url: url, status: status, at: a.current.at}
		return
	}
	if id != "" && a.current.id != "" && id != a.current.id {
		a.current.idOnly = true
		return
	}
	a.current = slot{}
}

// Lookup returns the current status when the occurrence presented at
// (instance, presented generation) belongs to the recorded cast and id or url
// identifies the current playlist. Pending is never consulted.
func (a *Active) Lookup(presented Fence, id, url string) (Status, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current.at.admits(presented) && a.current.matches(id, url) {
		return a.current.status, true
	}
	return "", false
}
