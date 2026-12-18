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

// Known limit: a future-only displayAt cast keeps the outgoing work on screen,
// and the host stamps that work's next slots with the new generation. If the
// outgoing and incoming documents share an id (or are both URL-only on the
// same URL) and their verdicts differ, those slots are attributed to the new
// verdict until the first cohort activates. Distinct ids miss, which is safe.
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

// ReconcileSoft records a SOFT refresh (refresh:true, the host's
// playback.update) about to be sent with verdict status. The host keeps the
// cast's playlist id and URL across it, and its generation does not say which
// document an occurrence shows: a deferred update, or one whose cohorts are
// all in the future, bumps the generation while the outgoing document stays
// selected, and any later reselection (wake, reload, policy) presents that
// document at the new generation under the same id. A changed verdict is
// therefore withdrawn and never re-bound by a soft refresh; an unchanged one
// is true of either document and stands. Omission until the next force
// display is the safe direction.
func (a *Active) ReconcileSoft(status Status) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current.set && a.current.status != status {
		a.current = slot{}
	}
}

// Lookup returns the current status when the occurrence presented at
// (instance, presented generation) belongs to the recorded cast and id or url
// identifies the current playlist.
func (a *Active) Lookup(presented Fence, id, url string) (Status, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current.at.admits(presented) && a.current.matches(id, url) {
		return a.current.status, true
	}
	return "", false
}
