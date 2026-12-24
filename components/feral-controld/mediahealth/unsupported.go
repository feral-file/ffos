package mediahealth

import "github.com/feral-file/ffos-user/components/feral-controld/contentpath"

// A source the device cannot play (contentpath.SourcePlayability) is judged by
// its spelling alone, every time it is asked about: never dialed, never
// stored, and never in the player's set of broken sources, because the player
// holds the same list and passes such an item over by itself.

func unsupportedSource(source string) bool {
	return contentpath.SourcePlayability(source) == contentpath.PlayUnsupported
}

func unsupportedResult(source string) ProbeResult {
	return ProbeResult{Source: redactForLog(source), Verdict: VerdictDead, Reason: ReasonUnsupportedScheme}
}

// unsupportedHealth is what an item with such a source reads as, on both
// status surfaces.
func unsupportedHealth(skipped bool) ItemHealth {
	h := ItemHealth{State: StateBroken, Category: CategoryUnsupported, Reason: ReasonUnsupportedScheme, Layer: LayerL0, Skipped: skipped}
	if !skipped {
		h.Unskipped = UnskippedPlayer
	}
	return h
}
