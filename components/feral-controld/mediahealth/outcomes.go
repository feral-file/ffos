package mediahealth

import (
	"sort"
)

// Outcomes is the player's bounded list of how its recent plays ended,
// failures AND successes (snapshot `playOutcomes`, feral-display
// protocol/README.md). It lives in player memory: Seq increments on every
// entry and restarts with the player. CastSeq changes when the selection does.
type Outcomes struct {
	CastSeq int64     `json:"castSeq"`
	Entries []Outcome `json:"entries"`
}

// Outcome is one entry.
type Outcome struct {
	Seq    int64  `json:"seq"`
	Source string `json:"source"`
	// Kind is ok | fail.
	Kind string `json:"kind"`
	// Stage names where the outcome was observed (see the Stage constants).
	Stage string `json:"stage"`
	// Code is stage-specific: the HTTP status for detect, the classifier's
	// verdict for frame.
	Code string `json:"code,omitempty"`
	// MediaType is set on an ok whose renderer proves the work rendered
	// (readyIsEvidence).
	MediaType string `json:"mediaType,omitempty"`
	// At is the player's own ISO timestamp, kept as reported.
	At string `json:"at,omitempty"`

	// frame is set by the Service for a StageFrame entry: what the capture
	// of the wall classified (wall.go). Never on the wire.
	frame *FrameEvidence
}

const (
	OutcomeOK   = "ok"
	OutcomeFail = "fail"

	// Stages. The player reports ready; detect, the source refused the
	// work with the HTTP status in Code; decode, its bytes are no known media
	// format; and other for every failure it does not blame on the source, kept
	// for the support bundle and never counts (reasonForStage).
	StageDetect = "detect"
	StageDecode = "decode"
	StageReady  = "ready"
	StageOther  = "other"
	// StageFrame is controld's own too: a capture of the wall, classified
	// (wall.go). Kind ok with code ok, or kind fail with code blank or
	// known_bad. Render-layer evidence for an HTML work.
	StageFrame = "frame"
)

// readyIsEvidence reports whether a `ready` outcome proves the source
// rendered. Only renderers that report their own load or decode failures
// count (image, video, audio, model). Opaque embeds (iframe, object, pdf)
// report ready for any document, an error page included, and an absent
// mediaType means detection never settled — neither is evidence.
func readyIsEvidence(o Outcome) bool {
	switch o.MediaType {
	case "image", "video", "audio", "model":
		return true
	}
	return false
}

// reasonForStage maps a failing stage to the record reason; "" for a stage
// that is not a failure of the source (ready, other) or unknown.
func reasonForStage(stage string) Reason {
	switch stage {
	case StageDetect:
		return ReasonRenderDetect
	case StageDecode:
		return ReasonRenderDecode
	case StageFrame:
		return ReasonRenderBlank
	}
	return ""
}

// outcomeReason is reasonForStage refined by the code where the stage alone
// does not say: a frame matching a known-bad fingerprint is
// render_known_bad, any other failing frame render_blank.
func outcomeReason(o Outcome) Reason {
	if o.Stage == StageFrame && o.Code == string(RenderKnownBad) {
		return ReasonRenderKnownBad
	}
	return reasonForStage(o.Stage)
}

// FrameEvidence is what a capture of the wall contributes besides its
// verdict: the classifier's measurements, for the record and for learning
// fingerprints.
type FrameEvidence struct {
	PHash    uint64
	Variance float64
	Label    string
	// Clipped is false when the capture fell back to the whole screen.
	Clipped bool
}

// Drainer tracks what has already been read from the player's list so each
// outcome is applied once. One per poller; not safe for concurrent use.
//
// The player numbers entries for its own lifetime, NOT per display request, so
// the cursor must survive one: resetting it there would re-apply the entries
// still in the list and let a display request corroborate itself. It resets
// only when the numbering may have restarted: a new player session (Reset) or
// a list whose highest seq is below the cursor (a restart nobody reported).
//
// A new session is not proof of a restarted player: a reconnect starts one
// too. The drainer therefore remembers the identity of the entries it
// consumed (seen). After a Reset, a list that still holds one is the same
// player talking, and what it consumed is skipped; only a list holding none of
// them is a restarted player.
type Drainer struct {
	castSeq int64
	lastSeq int64
	// resetPending is set by Reset and cleared by the first Drain that
	// sees a non-empty list and can classify it (same player or restarted).
	resetPending bool
	// seen holds the identities of consumed entries, FIFO-bounded at
	// seenCap, so one list of fresh entries can never evict the list a
	// reconnect still shows.
	seen  map[outcomeIdentity]struct{}
	order []outcomeIdentity
}

// outcomeIdentity is what makes one entry distinguishable from the same seq of
// a restarted player: the player's own timestamp (At) differs.
type outcomeIdentity struct {
	Seq    int64
	Source string
	Kind   string
	Stage  string
	At     string
}

// seenCap bounds the identity memory: the player keeps the last 32
// entries, so the list shown after a reconnect is still remembered
// whatever was consumed meanwhile.
const seenCap = 128

// Reset marks the cursor as possibly stale: a player session
// started. Whether the player actually restarted is decided by the next Drain
// against the remembered identities.
func (d *Drainer) Reset() {
	d.lastSeq = 0
	d.resetPending = true
}

// Drain returns the entries not yet seen, in seq order, and advances the
// cursor. gap is how many entries were lost between polls (the list
// wrapped). restarted is true when this drain established that the player
// restarted its numbering: a sequence rollback, or a reset followed by a
// list holding nothing remembered.
func (d *Drainer) Drain(o *Outcomes) (fresh []Outcome, gap int64, restarted bool) {
	if o == nil {
		return nil, 0, false
	}
	d.castSeq = o.CastSeq
	var maxSeq int64
	anySeen := false
	for _, e := range o.Entries {
		maxSeq = max(maxSeq, e.Seq)
		if _, ok := d.seen[identityOf(e)]; ok {
			anySeen = true
		}
	}
	if len(o.Entries) > 0 && maxSeq < d.lastSeq {
		// Sequence rollback: nothing in the list is at or past the cursor,
		// so the player restarted its numbering. Everything present is new.
		d.lastSeq = 0
		restarted = true
	}
	if d.resetPending && len(o.Entries) > 0 {
		// The generation bump is now classifiable: a ring that still
		// holds consumed entries is the surviving page (a reconnect);
		// one holding none of them is a new page.
		d.resetPending = false
		restarted = restarted || !anySeen
	}
	if restarted {
		d.seen, d.order = nil, nil
	}
	entries := make([]Outcome, 0, len(o.Entries))
	for _, e := range o.Entries {
		if e.Seq <= d.lastSeq || e.Source == "" {
			continue
		}
		if _, ok := d.seen[identityOf(e)]; ok {
			continue
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
	if len(entries) > 0 {
		if d.lastSeq > 0 && entries[0].Seq > d.lastSeq+1 {
			gap = entries[0].Seq - d.lastSeq - 1
		}
		for _, e := range entries {
			d.remember(identityOf(e))
		}
	}
	if len(o.Entries) > 0 {
		// Everything at or below the list's top is now either consumed or
		// remembered, so the cursor can skip past it even when the fresh
		// set was empty (the reconnect case, where lastSeq was 0).
		d.lastSeq = max(d.lastSeq, maxSeq)
	}
	return entries, gap, restarted
}

func (d *Drainer) remember(id outcomeIdentity) {
	if d.seen == nil {
		d.seen = make(map[outcomeIdentity]struct{}, seenCap)
	}
	if _, ok := d.seen[id]; ok {
		return
	}
	d.seen[id] = struct{}{}
	d.order = append(d.order, id)
	if len(d.order) > seenCap {
		delete(d.seen, d.order[0])
		d.order = d.order[1:]
	}
}

func identityOf(e Outcome) outcomeIdentity {
	return outcomeIdentity{Seq: e.Seq, Source: e.Source, Kind: e.Kind, Stage: e.Stage, At: e.At}
}
