package sigverify

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/display-protocol/dp1-go/sign"
)

// RefusedError is why a document is not played: DP-1 §7.1 could not be
// established for it (error `sigInvalid` in §14). The text goes to the sender
// verbatim, so it holds only the role and the closed reason vocabulary, never
// a URL, a kid or document text.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "sigInvalid: " + e.Reason }

// IsRefused reports whether err is (or wraps) a RefusedError.
func IsRefused(err error) bool {
	var refused *RefusedError
	return errors.As(err, &refused)
}

// VerifyLegacy checks a document that carries only the v1.0.x `signature`
// (DP-1 §7.1.2) against the keys the caller trusts for it: the feed's JWKS for
// a fetched document, the signer of a capsule. A key that verifies turns the
// verdict valid. A `signatures` member takes priority (§7.1.3) whatever it
// holds, so a document that has one, even empty or null, is left alone.
func (v *Verdict) VerifyLegacy(raw []byte, trusted ...ed25519.PublicKey) {
	if v == nil || v.Status != StatusUnsigned || !v.LegacyPresent {
		return
	}
	env, err := readEnvelope(raw)
	if err != nil || env.Signatures != nil {
		return
	}
	var legacy string
	if err := json.Unmarshal(env.Signature, &legacy); err != nil {
		return
	}
	for _, key := range trusted {
		if sign.VerifyLegacyEd25519(raw, legacy, key) == nil {
			v.Status, v.Reason = StatusValid, ""
			return
		}
	}
}

// Refusal is the one place that decides which verdicts stop playback. A nil
// verdict is verification turned off and plays. Otherwise DP-1 §7.1 applies as
// written and a document plays only when it is established:
//   - it is signed (§7.1.3); a legacy signature no trusted key verifies is not;
//   - a feed or curator signature verifies, and every agent one (§7.1.1);
//   - no signature fails a check that was run.
//
// A signature of another role whose algorithm dp1-go does not implement was not
// checked, so it neither counts nor fails. That document is still reported
// `invalid`.
func (v *Verdict) Refusal() error {
	switch {
	case v == nil || v.Status == StatusValid:
		return nil
	case v.Status == StatusUnsigned && v.LegacyPresent:
		return &RefusedError{Reason: "legacy signature not verified by a trusted key"}
	case v.Status == StatusUnsigned:
		return &RefusedError{Reason: ReasonUnsigned}
	case len(v.Signers) == 0:
		return &RefusedError{Reason: v.Reason}
	}
	published := false
	for _, s := range v.Signers {
		switch {
		case s.OK:
			published = published || isPublishingSigner(s)
		case s.Reason == ReasonUnsupportedAlg && knownRole(s.Role) && s.Role != dp1playlist.RoleAgent:
		default:
			return &RefusedError{Reason: fmt.Sprintf("%s signature invalid: %s", roleOrUnknown(s.Role), s.Reason)}
		}
	}
	if !published {
		return &RefusedError{Reason: ReasonNoFeedOrCurator}
	}
	return nil
}
