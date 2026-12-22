// Package ffplayerfixtures holds LITERAL wire-payload strings the shipped
// ff-player produces, copied verbatim (not reconstructed) from its source.
// Every constant's doc comment names the exact ff-player file:lines it was
// copied from, AS OF the commit checked out at /Users/yehboyang/ff-player
// when this package was written.
//
// This is the tracked, executable form of the controld<->ff-player wire
// contract. Hand-built mocks in each package's own tests exercise the SHAPE of
// the contract; these fixtures exercise the ACTUAL BYTES a real player
// produces, so a drift on either side of the contract fails a test instead of
// passing both sides' independently-mocked suites.
//
// MAINTENANCE: whenever the cited ff-player source changes in a way that
// changes what it sends over the wire (a renamed field, a new refusal
// reason, a different envelope shape, a bumped protocol/contract version),
// update the corresponding constant here to match — literally, not just in
// spirit — and re-run `go test ./...` in this module to see every consumer
// that needs a matching update. A stale fixture that silently drifts from
// the real player is worse than no fixture at all: it certifies a contract
// ff-player no longer honors.
package ffplayerfixtures

// --- checkStatus replies (the stamp transport) ------------------------------
//
// Envelope: CDPRequestHandler.ts's handleCommandRequest default case
// (ff-player src/services/cdp-handler/CDPRequestHandler.ts:157-164) wraps
// every CanvasService.processMessage() result as
// `{messageID, message: responseMessage}`. message shape: ff-player src/services/CanvasService.ts:700-742
// (CanvasService.getStatus(), the checkStatus command handler — dispatch at
// :634-635); the `stamp` field's contract is documented at
// ff-player src/models/cast_request_reply.model.ts:68-75 and
// CanvasService.ts:710-720. A player carrying this feature ALWAYS includes
// the `stamp` key — "" when the session hasn't stamped the document yet,
// the stamp string once it has. Only a player that predates the stamp
// contract entirely omits the key.
//
// Every real getStatus reply also carries deviceSettings/isPaused/sleepMode/
// loopMode/shuffle (CanvasService.ts:722-741) regardless of stamp support —
// these three fixtures include them at their idle-player defaults
// (Scaling.Fit="fit", ViewMode.landscape="landscape",
// TombstoneMode.Timed="timed", LoopMode.playlist="playlist") to stay
// byte-accurate to the real reply shape, per this package's copied-verbatim
// invariant. castCommand/playlist/playlistUrl/items/defaultDuration are
// omitted because they decode from `undefined` fields on an idle player with
// nothing displayed, and JSON.stringify drops undefined object properties.

const (
	// CheckStatusReplyStampPresentEmpty: a new player whose current document
	// has no stamp of its own yet (a fresh mount, or a document the session
	// never stamped — e.g. right after a feral-watchdog-driven navigation).
	CheckStatusReplyStampPresentEmpty = `{"messageID":"1","message":{"ok":true,"index":0,"stamp":"","deviceSettings":{"scaling":"fit","orientation":"landscape","tombstone":"timed"},"isPaused":false,"sleepMode":false,"loopMode":"playlist","shuffle":false}}`

	// CheckStatusReplyStampPresentValue: a new player echoing back a real
	// stamp the session previously wrote.
	CheckStatusReplyStampPresentValue = `{"messageID":"1","message":{"ok":true,"index":0,"stamp":"42-1a2b3c","deviceSettings":{"scaling":"fit","orientation":"landscape","tombstone":"timed"},"isPaused":false,"sleepMode":false,"loopMode":"playlist","shuffle":false}}`

	// CheckStatusReplyStampAbsent: an OLD player that predates the stamp
	// contract entirely — the `stamp` key is not present at all, not merely
	// empty. This is the ONLY shape that must classify as "source
	// unavailable" (present == false); both stamp variants above must
	// classify as present == true regardless of the string value. The
	// sibling deviceSettings/isPaused/sleepMode/loopMode/shuffle fields
	// predate the stamp contract by a wide margin, so an old player still
	// carries them; only `stamp` itself is missing.
	CheckStatusReplyStampAbsent = `{"messageID":"1","message":{"ok":true,"index":0,"deviceSettings":{"scaling":"fit","orientation":"landscape","tombstone":"timed"},"isPaused":false,"sleepMode":false,"loopMode":"playlist","shuffle":false}}`
)
