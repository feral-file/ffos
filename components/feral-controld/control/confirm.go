package control

import (
	"bytes"
	"encoding/json"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

// Phone confirmation (§5.8). An owner whose platform is `other` (a browser)
// runs everything an owner may, except that a sensitive command first needs
// a phone owner's explicit yes. The device holds the QUESTION, never the
// command: once a phone allowed it, the browser sends the identical command
// again and that request is the one that runs, so a browser that went away
// leaves nothing behind to execute.

// Command names of the phone's side. They are executed by the Authority.
const (
	CmdListConfirmations  = "listConfirmations"
	CmdAnswerConfirmation = "answerConfirmation"
)

const (
	platformOther = "other"
	platformCLI   = "cli"
	// confirmationTTL covers noticing the browser's message, finding the
	// phone and opening the app: there is no push notification.
	confirmationTTL = 5 * 60
	// confirmationDenyHold is how long a phone's no silences that browser.
	confirmationDenyHold = 60
	// confirmationInterval spaces the questions one browser may put to the
	// phones by changing its command.
	confirmationInterval = 5
	// maxConfirmationRequest bounds what is held and shown. An RSA-8192 SSH
	// key, the largest real request, is under 1.5 KiB.
	maxConfirmationRequest = 4 << 10
)

// unconfirmedOwnerCommands are the owner-tier commands a browser runs without
// asking. Every other owner-tier command, unknown ones included, needs the
// phone, so a command added without a decision fails closed.
var unconfirmedOwnerCommands = map[string]bool{
	string(commands.CMD_DISPLAY_CAPSULE):            true,
	string(commands.CMD_CLEAR_DISPLAY_CACHE):        true,
	string(commands.CMD_GET_ARTWORK_PERMISSIONS):    true,
	string(commands.CMD_UPDATE_TO_LATEST):           true,
	string(commands.CMD_SET_DEVICE_NAME):            true,
	string(commands.CMD_SHOW_PAIRING_QR_CODE):       true,
	string(commands.CMD_START_MINT_PAIRING_SESSION): true,
	string(commands.CMD_GET_MINT_PAIRING_SESSION):   true,
	string(commands.CMD_JOIN_MINT_PAIRING_CHANNEL):  true,
	string(commands.CMD_CLOSE_MINT_PAIRING_SESSION): true,
	string(commands.CMD_SET_CONTENT_POLICY):         true,
	string(commands.CMD_SET_SERIES_PLAYBACK):        true,
	string(commands.CMD_SET_AUTO_UPDATE):            true,
	string(commands.CMD_ANALYTICS_TOGGLE):           true,
	string(commands.CMD_BETA_FEATURES_TOGGLE):       true,
	string(commands.CMD_SHUTDOWN):                   true,
	CmdListControllers:                              true,
	CmdCaptureScreenshot:                            true,
	"disconnect":                                    true,
}

// confirmation is one question, at most one per browser. Memory only: a
// restart forgets it and the browser asks again.
type confirmation struct {
	id        string
	cmd       string
	req       json.RawMessage
	createdAt int64
	expiresAt int64
	allowed   bool
	denied    bool
}

// isPhone reports whether platform names the Feral File app. It is what the
// controller called itself (§5.8): it sorts honest clients and stolen keys,
// not a program that lies about what it is.
func isPhone(platform string) bool {
	return platform == "ios" || platform == "android"
}

// isPhoneOwner reports whether g may answer confirmations.
func isPhoneOwner(g Grant, now int64) bool {
	return g.Role == RoleOwner && g.Active(now) && isPhone(g.Platform)
}

// needsConfirmation reports whether g must ask a phone before cmd. Without a
// phone owner there is nobody to ask, and refusing would lock the only owner
// out. The last_owner rule (leavesNoOwner) keeps the last phone from leaving
// other owners behind, so that is a device no phone ever owned, or one from
// firmware before the rule.
//
// ff-cli asks for one thing only, opening SSH: it is root on the device, and
// ff-cli's keys are a file any program of its user can copy.
func (a *Authority) needsConfirmation(g Grant, c RequestClaims, now int64) bool {
	switch {
	case g.Platform == platformCLI:
		if !opensSSH(c) {
			return false
		}
	case g.Platform != platformOther || TierOf(c.Cmd) != TierOwner || unconfirmedOwnerCommands[c.Cmd] || isSelfRevoke(c, g.Ctl):
		return false
	}
	return a.hasPhoneOwner(now)
}

func (a *Authority) hasPhoneOwner(now int64) bool {
	for _, o := range a.store.Grants() {
		if isPhoneOwner(o, now) {
			return true
		}
	}
	return false
}

// opensSSH reports whether c is an sshAccess that may open SSH: every one
// but exactly {"enabled":false}. The executor reads the request through
// other decoders than this one, so nothing is inferred from a request that
// has more to it (an "Enabled" beside "enabled" reads differently there).
func opensSSH(c RequestClaims) bool {
	if c.Cmd != string(commands.CMD_SSH_ACCESS) {
		return false
	}
	m, err := strictObject(c.Req, []string{"enabled"}, nil)
	if err != nil {
		return true
	}
	enabled, err := boolMember(m, "enabled")
	return err != nil || enabled
}

// cliRefused reports what no ff-cli grant does, with or without a phone's
// yes (§5.8). Who has access is decided on the phone: ff-cli lists
// controllers and removes itself, and adds, changes or removes nobody else.
// And it opens SSH only where a phone owner can be asked.
func (a *Authority) cliRefused(g Grant, c RequestClaims, now int64) bool {
	if g.Platform != platformCLI {
		return false
	}
	switch c.Cmd {
	case CmdRegisterController, CmdApproveController, CmdReleaseOwnership:
		return true
	case CmdRevokeController:
		return !isSelfRevoke(c, g.Ctl)
	}
	return opensSSH(c) && !a.hasPhoneOwner(now)
}

// browserChangesOwner reports whether g, a browser, asks to decide who owns
// the device beside an owner of another kind (a phone, ff-cli). That is
// decided where an owner can hold the decision, and a phone's yes is not
// enough: the phone that answers is not the owner removed, and with the last
// phone gone a browser would need no yes for anything. So, of a browser:
//
//   - revokeController of an owner of another kind is refused;
//   - approveController and registerController never rewrite an owner, of
//     any kind, itself included: a grant's platform is what its request says,
//     and a browser that could rewrite it would stop being one;
//   - neither makes an owner while an owner of another kind exists: the key
//     could be the browser's own under another platform;
//   - releaseOwnership is refused while an owner of another kind exists, and
//     factoryReset, which ends ownership too, when none of them is a phone
//     that could be asked.
//
// A browser still removes itself, other browsers and controllers that are no
// owners, adds controllers that are no owners, and does all of this on a
// device whose owners are all browsers.
func (a *Authority) browserChangesOwner(g Grant, c RequestClaims, now int64) bool {
	if g.Platform != platformOther {
		return false
	}
	gs := a.store.Grants()
	others, phones := false, false
	for _, o := range gs {
		if o.Role == RoleOwner && o.Active(now) && o.Platform != platformOther {
			others = true
			phones = phones || isPhoneOwner(o, now)
		}
	}
	switch c.Cmd {
	case CmdReleaseOwnership:
		return others
	case string(commands.CMD_FACTORY_RESET):
		return others && !phones
	case CmdRevokeController, CmdApproveController, CmdRegisterController:
	default:
		return false
	}
	// Read loosely: a request that does not parse is answered
	// invalid_request where it is executed.
	var m struct {
		Ctl  string          `json:"ctl"`
		Sig  json.RawMessage `json:"sig"`
		Role string          `json:"role"`
	}
	if json.Unmarshal(c.Req, &m) != nil {
		return false
	}
	target := m.Ctl
	if c.Cmd == CmdRegisterController {
		sig, err := ParsePublicJWK(m.Sig)
		if err != nil {
			return false
		}
		target = sig.Thumbprint()
	}
	i := indexOf(gs, target)
	owner := i >= 0 && gs[i].Role == RoleOwner && gs[i].Active(now)
	if c.Cmd == CmdRevokeController {
		return owner && gs[i].Platform != platformOther
	}
	return owner || (others && Role(m.Role) == RoleOwner)
}

// leavesNoOwner is the last_owner rule (§5.5): whether owner gs[i] may not
// stop being one. The phone is where ownership ends: a phone owner is left
// behind only by another phone owner, so the last phone cannot leave beside
// a computer or a browser, and gives the device up with releaseOwnership,
// which revokes them all. An owner that is no phone may leave beside any
// other owner.
func leavesNoOwner(gs []Grant, i int, now int64) bool {
	for j, g := range gs {
		if j != i && g.Role == RoleOwner && g.Active(now) && (isPhone(g.Platform) || !isPhone(gs[i].Platform)) {
			return false
		}
	}
	return true
}

// confirm decides a command that needsConfirmation. ok means a phone allowed
// exactly this command: the yes is spent and the caller runs it. Otherwise
// the returned reply is final.
func (a *Authority) confirm(adm *Admission, c RequestClaims, g Grant, window Window, now int64) (out *Admission, ok bool, err error) {
	h := a.confirmations[g.Ctl]
	// A clock stepped back must not stretch a no, or the life of a yes.
	if h != nil && (now >= h.expiresAt || now < h.createdAt) {
		delete(a.confirmations, g.Ctl)
		h = nil
	}
	same := h != nil && h.cmd == c.Cmd && bytes.Equal(h.req, c.Req)
	if same && h.allowed {
		delete(a.confirmations, g.Ctl)
		return nil, true, nil
	}
	refuse := func(code string, res any) (*Admission, bool, error) {
		if err := a.store.Update(setWindow(g.Ctl, window)); err != nil {
			out, err := a.persistFailure(adm)
			return out, false, err
		}
		out, err := a.fail(adm, code, res)
		return out, false, err
	}
	asking := func(h *confirmation) any { return map[string]any{"id": h.id, "expiresAt": h.expiresAt} }
	switch {
	case h != nil && h.denied:
		return refuse(CodeConfirmationDenied, nil)
	case same:
		return refuse(CodeConfirmationRequired, asking(h))
	case len(c.Req) > maxConfirmationRequest:
		return refuse(CodeInvalidRequest, nil)
	case h != nil && now-h.createdAt < confirmationInterval:
		return refuse(CodeRateLimited, nil)
	}
	id, err := a.randBytes(16)
	if err != nil {
		out, err := a.persistFailure(adm)
		return out, false, err
	}
	// A different command replaces the question under a new id, so a yes to
	// what the phone was showing can never reach the new one.
	h = &confirmation{id: b64u(id), cmd: c.Cmd, req: bytes.Clone(c.Req), createdAt: now, expiresAt: now + confirmationTTL}
	out, _, err = refuse(CodeConfirmationRequired, asking(h))
	if err != nil || out.Code != CodeConfirmationRequired {
		return out, false, err
	}
	a.confirmations[g.Ctl] = h
	// The notification only says "look": the app reads what is asked with
	// listConfirmations, from a signed reply.
	for _, o := range a.store.Grants() {
		if !isPhoneOwner(o, now) {
			continue
		}
		if s, err := a.sealLocked(o, NotificationConfirmationRequest, asking(h), now); err == nil {
			out.Notifications = append(out.Notifications, s)
			out.Notices = append(out.Notices, Notice{Ctl: o.Ctl, Type: NotificationConfirmationRequest, Body: asking(h)})
		}
	}
	return out, false, nil
}

type confirmationView struct {
	ID        string          `json:"id"`
	Ctl       string          `json:"ctl"`
	Label     string          `json:"label"`
	Command   string          `json:"command"`
	Request   json.RawMessage `json:"request"`
	ExpiresAt int64           `json:"expiresAt"`
	// Whose access the request changes; see describeTarget.
	Target     string `json:"target,omitempty"`
	TargetSelf bool   `json:"targetSelf,omitempty"`
	Code       string `json:"code,omitempty"`
}

// answerCommand runs the phone's two commands. The window is durable first.
func (a *Authority) answerCommand(adm *Admission, c RequestClaims, g Grant, window Window, now int64) (*Admission, error) {
	if err := a.store.Update(setWindow(g.Ctl, window)); err != nil {
		return a.persistFailure(adm)
	}
	failure := func(reason string) (*Admission, error) {
		return a.fail(adm, CodeCommandFailed, map[string]string{"error": reason})
	}
	if c.Cmd == CmdListConfirmations {
		if _, err := strictObject(c.Req, nil, nil); err != nil {
			return failure("invalid_request")
		}
		views := []confirmationView{}
		for _, o := range a.store.Grants() {
			if h := a.confirmations[o.Ctl]; h.waiting(now) && o.Active(now) {
				v := confirmationView{ID: h.id, Ctl: o.Ctl, Label: o.Label, Command: h.cmd, Request: h.req, ExpiresAt: h.expiresAt}
				a.describeTarget(&v, g.Ctl, now)
				views = append(views, v)
			}
		}
		return a.succeed(adm, map[string]any{"confirmations": views})
	}
	m, err := strictObject(c.Req, []string{"id", "allow"}, nil)
	if err != nil {
		return failure("invalid_request")
	}
	id, err1 := stringMember(m, "id")
	allow, err2 := boolMember(m, "allow")
	if err1 != nil || err2 != nil {
		return failure("invalid_request")
	}
	for _, h := range a.confirmations {
		if h.id != id || !h.waiting(now) {
			continue
		}
		if allow {
			h.allowed = true
		} else {
			h.denied, h.expiresAt = true, now+confirmationDenyHold
		}
		return a.succeed(adm, struct{}{})
	}
	return failure("not_found")
}

// describeTarget says whose access a request changes, as a phone's person
// knows it: a label instead of a thumbprint. A pending request comes with the
// code its requester shows (§5.4), because its label is only what a stranger
// called itself. registerController names its controller by key, so a target
// there means "already has access", not a new one.
func (a *Authority) describeTarget(v *confirmationView, phone string, now int64) {
	var m struct {
		Ctl string          `json:"ctl"`
		Sig json.RawMessage `json:"sig"`
	}
	if json.Unmarshal(v.Request, &m) != nil {
		return
	}
	ctl := m.Ctl
	if v.Command == CmdRegisterController {
		sig, err := ParsePublicJWK(m.Sig)
		if err != nil {
			return
		}
		ctl = sig.Thumbprint()
	}
	if g, ok := a.store.Grant(ctl); ok && g.Active(now) {
		v.Target, v.TargetSelf = g.Label, ctl == phone
		return
	}
	if p, ok := a.pending[ctl]; ok && v.Command != CmdRegisterController {
		v.Target, v.Code = p.enroll.Label, a.approvalCode(ctl)
		return
	}
	ds := a.store.DisplayGrants()
	if i := indexOfDisplay(ds, ctl); i >= 0 {
		v.Target = ds[i].Origin
	}
}

func (h *confirmation) waiting(now int64) bool {
	return h != nil && !h.allowed && !h.denied && now < h.expiresAt
}
