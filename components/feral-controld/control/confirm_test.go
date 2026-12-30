package control

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func platformGrant(c *testCtl, role Role, platform string) Grant {
	g := c.grant(role)
	g.Platform = platform
	return g
}

// confirmDevice is an FF1 owned by a phone, with a browser as second owner.
func confirmDevice(t *testing.T) (d *testDevice, phone, browser *testCtl) {
	t.Helper()
	phone, browser = newTestCtl(t, "phone"), newTestCtl(t, "browser")
	return newTestDevice(t, platformGrant(phone, RoleOwner, "ios"), platformGrant(browser, RoleOwner, "other")), phone, browser
}

func (d *testDevice) questions(phone *testCtl) []confirmationView {
	d.t.Helper()
	var res struct{ Confirmations []confirmationView }
	if err := json.Unmarshal(d.expectOK(phone, d.cmdClaims(phone, CmdListConfirmations, `{}`)).Res, &res); err != nil {
		d.t.Fatal(err)
	}
	return res.Confirmations
}

func (d *testDevice) answer(phone *testCtl, id string, allow string) RequestClaims {
	return d.cmdClaims(phone, CmdAnswerConfirmation, `{"id":"`+id+`","allow":`+allow+`}`)
}

const sshReq = `{"enabled":true,"publicKey":"ssh-ed25519 AAAA"}`

func TestConfirmationAllowsOneIdenticalCommand(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	rc := d.cmdClaims(browser, "sshAccess", sshReq)
	adm := d.send(browser, rc)
	r := d.final(adm, rc)
	if r.Code != CodeConfirmationRequired || adm.Execute() || adm.Principal.ControllerID != "" {
		t.Fatalf("first: %+v", r)
	}
	if len(adm.Notices) != 1 || adm.Notices[0].Ctl != phone.ctl || adm.Notices[0].Type != NotificationConfirmationRequest || len(adm.Notifications) != 1 {
		t.Fatalf("notices = %+v", adm.Notices)
	}
	qs := d.questions(phone)
	if len(qs) != 1 || qs[0].Ctl != browser.ctl || qs[0].Label != "browser" || qs[0].Command != "sshAccess" || string(qs[0].Request) != sshReq ||
		!strings.Contains(string(r.Res), qs[0].ID) {
		t.Fatalf("questions = %+v, reply %s", qs, r.Res)
	}
	// Asking again keeps the question and does not notify again.
	rc = d.cmdClaims(browser, "sshAccess", sshReq)
	adm = d.send(browser, rc)
	if again := d.final(adm, rc); again.Code != CodeConfirmationRequired || string(again.Res) != string(r.Res) || len(adm.Notices) != 0 {
		t.Fatalf("again: %+v", again)
	}
	d.expectOK(phone, d.answer(phone, qs[0].ID, "true"))
	if len(d.questions(phone)) != 0 {
		t.Fatal("answered question still listed")
	}
	if adm := d.expectExecute(browser, d.cmdClaims(browser, "sshAccess", sshReq)); string(adm.Request) != sshReq || adm.Principal.Role != RoleOwner {
		t.Fatalf("admission = %+v", adm)
	}
	d.expectCode(browser, d.cmdClaims(browser, "sshAccess", sshReq), CodeConfirmationRequired)
}

func TestConfirmationIsBoundToWhatThePhoneSaw(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	d.expectCode(browser, d.cmdClaims(browser, "sshAccess", sshReq), CodeConfirmationRequired)
	shown := d.questions(phone)[0].ID
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeRateLimited)
	d.advance(confirmationInterval)
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeConfirmationRequired)
	if r := d.expectCode(phone, d.answer(phone, shown, "true"), CodeCommandFailed); string(r.Res) != `{"error":"not_found"}` {
		t.Fatalf("stale yes: %s", r.Res)
	}
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeConfirmationRequired)
	// A yes covers those exact arguments.
	d.expectOK(phone, d.answer(phone, d.questions(phone)[0].ID, "true"))
	d.advance(confirmationInterval)
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{"a":1}`), CodeConfirmationRequired)
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeRateLimited)
}

func TestConfirmationDeniedAndExpired(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	ask := func() RequestClaims { return d.cmdClaims(browser, "factoryReset", `{}`) }
	d.expectCode(browser, ask(), CodeConfirmationRequired)
	d.expectOK(phone, d.answer(phone, d.questions(phone)[0].ID, "false"))
	d.expectCode(browser, ask(), CodeConfirmationDenied)
	d.expectCode(browser, d.cmdClaims(browser, "sshAccess", sshReq), CodeConfirmationDenied)
	d.expectExecute(browser, d.cmdClaims(browser, "setVolume", `{"percent":1}`))
	d.advance(confirmationDenyHold)
	d.expectCode(browser, ask(), CodeConfirmationRequired)
	q := d.questions(phone)[0]
	d.expectOK(phone, d.answer(phone, q.ID, "true"))
	d.advance(confirmationTTL)
	d.expectCode(browser, ask(), CodeConfirmationRequired)
	if d.questions(phone)[0].ID == q.ID {
		t.Fatal("an expired yes was reused")
	}
	d.expectCode(browser, d.cmdClaims(browser, "sshAccess", `{"publicKey":"`+strings.Repeat("a", maxConfirmationRequest)+`"}`), CodeInvalidRequest)
}

func TestOnlyAPhoneOwnerAnswers(t *testing.T) {
	phone, browser, cli, kid := newTestCtl(t, "phone"), newTestCtl(t, "browser"), newTestCtl(t, "cli"), newTestCtl(t, "kid")
	d := newTestDevice(t, platformGrant(phone, RoleOwner, "android"), platformGrant(browser, RoleOwner, "other"),
		platformGrant(cli, RoleOwner, "cli"), platformGrant(kid, RoleController, "ios"))
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeConfirmationRequired)
	id := d.questions(phone)[0].ID
	for _, c := range []*testCtl{browser, cli, kid} {
		d.expectCode(c, d.answer(c, id, "true"), CodePermissionDenied)
		d.expectCode(c, d.cmdClaims(c, CmdListConfirmations, `{}`), CodePermissionDenied)
	}
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeConfirmationRequired)
	// Phones and ff-cli keep running everything directly.
	d.expectExecute(phone, d.cmdClaims(phone, "factoryReset", `{}`))
	d.expectExecute(cli, d.cmdClaims(cli, "sshAccess", sshReq))
}

func TestAuthorityCommandsAfterConfirmation(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	next := newTestCtl(t, "next")
	req := registerReq(t, next, RoleController, "")
	d.expectCode(browser, d.cmdClaims(browser, CmdRegisterController, req), CodeConfirmationRequired)
	if _, ok := d.a.store.Grant(next.ctl); ok {
		t.Fatal("registered before the phone answered")
	}
	d.expectOK(phone, d.answer(phone, d.questions(phone)[0].ID, "true"))
	d.expectOK(browser, d.cmdClaims(browser, CmdRegisterController, req))
	d.expectCode(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+next.ctl+`"}`), CodeConfirmationRequired)
	if q := d.questions(phone)[0]; q.Target != "next" {
		t.Fatalf("target = %q", q.Target)
	}
	d.advance(confirmationInterval)
	// Leaving needs nobody's permission, and takes the open question along.
	d.expectCode(browser, d.cmdClaims(browser, "factoryReset", `{}`), CodeConfirmationRequired)
	d.expectOK(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+browser.ctl+`"}`))
	if len(d.questions(phone)) != 0 {
		t.Fatal("a revoked browser's question is still listed")
	}
}

func TestBrowserIsNotTheOwnerLeftBehind(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	for _, rc := range []RequestClaims{
		d.cmdClaims(phone, CmdRevokeController, `{"ctl":"`+phone.ctl+`"}`),
		d.cmdClaims(phone, CmdApproveController, `{"ctl":"`+phone.ctl+`","role":"controller"}`),
	} {
		if r := d.expectCode(phone, rc, CodeCommandFailed); string(r.Res) != `{"error":"last_owner"}` {
			t.Fatalf("%s: %s", rc.Cmd, r.Res)
		}
	}
	d.expectOK(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+browser.ctl+`"}`))
}

// Who owns the device is not a browser's to change, with or without a
// phone's yes: the phone that answers is not the owner removed.
func TestBrowserCannotChangeAnOwnerOfAnotherKind(t *testing.T) {
	phone, browser, cli, other, kid := newTestCtl(t, "phone"), newTestCtl(t, "browser"), newTestCtl(t, "cli"), newTestCtl(t, "other"), newTestCtl(t, "kid")
	d := newTestDevice(t, platformGrant(phone, RoleOwner, "ios"), platformGrant(browser, RoleOwner, "other"),
		platformGrant(cli, RoleOwner, "cli"), platformGrant(other, RoleOwner, "other"), platformGrant(kid, RoleController, "ios"))
	for _, owner := range []*testCtl{phone, cli} {
		for _, rc := range []RequestClaims{
			d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+owner.ctl+`"}`),
			d.cmdClaims(browser, CmdApproveController, `{"ctl":"`+owner.ctl+`","role":"controller"}`),
			d.cmdClaims(browser, CmdRegisterController, registerReq(t, owner, RoleController, "")),
		} {
			d.expectCode(browser, rc, CodePermissionDenied)
		}
	}
	d.expectCode(browser, d.cmdClaims(browser, CmdReleaseOwnership, `{}`), CodePermissionDenied)
	// Nor does it make an owner, whose key could be its own under another
	// platform, or rewrite one: itself as "cli", another browser as less.
	stranger := newTestCtl(t, "stranger")
	rc := d.claims(stranger, OpRequestAccess)
	rc.Enroll = stranger.enroll("")
	if r := d.final(d.send(stranger, rc), rc); r.Code != "" {
		t.Fatalf("requestAccess: %+v", r)
	}
	for _, rc := range []RequestClaims{
		d.cmdClaims(browser, CmdRegisterController, registerReq(t, newTestCtl(t, "mine"), RoleOwner, "")),
		d.cmdClaims(browser, CmdRegisterController, registerReq(t, browser, RoleOwner, "")),
		d.cmdClaims(browser, CmdRegisterController, registerReq(t, other, RoleController, "")),
		d.cmdClaims(browser, CmdApproveController, `{"ctl":"`+stranger.ctl+`","role":"owner"}`),
		d.cmdClaims(browser, CmdApproveController, `{"ctl":"`+kid.ctl+`","role":"owner"}`),
		d.cmdClaims(browser, CmdApproveController, `{"ctl":"`+other.ctl+`","role":"controller"}`),
	} {
		d.expectCode(browser, rc, CodePermissionDenied)
	}
	if g, _ := d.a.store.Grant(browser.ctl); g.Platform != platformOther {
		t.Fatalf("the browser became %q", g.Platform)
	}
	if len(d.questions(phone)) != 0 {
		t.Fatal("the phone was asked what a browser may not do")
	}
	// What is not an owner of another kind still waits for the phone.
	d.expectCode(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+kid.ctl+`"}`), CodeConfirmationRequired)
	d.advance(confirmationInterval)
	d.expectCode(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+other.ctl+`"}`), CodeConfirmationRequired)
	// The owners of another kind do it as before.
	d.expectOK(cli, d.cmdClaims(cli, CmdRevokeController, `{"ctl":"`+phone.ctl+`"}`))
}

// Beside ff-cli alone there is no phone to ask, and nothing a browser could
// not do before: it does not end the ownership by another name.
func TestBrowserBesideACliDoesNotResetOrRelabel(t *testing.T) {
	browser, cli := newTestCtl(t, "browser"), newTestCtl(t, "cli")
	d := newTestDevice(t, platformGrant(browser, RoleOwner, "other"), platformGrant(cli, RoleOwner, "cli"))
	for _, rc := range []RequestClaims{
		d.cmdClaims(browser, "factoryReset", `{}`),
		d.cmdClaims(browser, CmdReleaseOwnership, `{}`),
		d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+cli.ctl+`"}`),
		d.cmdClaims(browser, CmdRegisterController, registerReq(t, browser, RoleOwner, "")),
		d.cmdClaims(browser, CmdRegisterController, registerReq(t, newTestCtl(t, "mine"), RoleOwner, "")),
	} {
		d.expectCode(browser, rc, CodePermissionDenied)
	}
	d.expectExecute(browser, d.cmdClaims(browser, "sshAccess", sshReq))
	d.expectExecute(cli, d.cmdClaims(cli, "factoryReset", `{}`))
}

// A device whose owners are all browsers is theirs to release.
func TestBrowsersAloneRelease(t *testing.T) {
	browser, other := newTestCtl(t, "browser"), newTestCtl(t, "other")
	d := newTestDevice(t, platformGrant(browser, RoleOwner, "other"), platformGrant(other, RoleOwner, "other"))
	d.register(browser, newTestCtl(t, "phone"), RoleController, "")
	d.expectOK(browser, d.cmdClaims(browser, CmdRevokeController, `{"ctl":"`+other.ctl+`"}`))
	d.expectOK(browser, d.cmdClaims(browser, CmdReleaseOwnership, `{}`))
}

func TestBrowserAloneIsNotLockedOut(t *testing.T) {
	browser := newTestCtl(t, "browser")
	d := newTestDevice(t, platformGrant(browser, RoleOwner, "other"))
	d.expectExecute(browser, d.cmdClaims(browser, "factoryReset", `{}`))
}

// The approved list, exactly: a new owner-tier command lands here until
// someone decides it may run without the phone.
func TestCommandsThatNeedAPhone(t *testing.T) {
	var got []string
	for cmd, tier := range commandTiers {
		if tier == TierOwner && !unconfirmedOwnerCommands[cmd] {
			got = append(got, cmd)
		}
	}
	slices.Sort(got)
	want := []string{CmdAnswerConfirmation, CmdApproveController, "factoryReset", CmdListConfirmations, "mintPairingApprovalDecision",
		CmdRegisterController, CmdReleaseOwnership, CmdRevokeController, "setArtworkPermissions", CmdSetLanControl, "sshAccess", "startWifiSetup"}
	if !slices.Equal(got, want) {
		t.Fatalf("need a phone: %v\nwant %v", got, want)
	}
	for cmd := range unconfirmedOwnerCommands {
		if commandTiers[cmd] != TierOwner {
			t.Errorf("%s is listed but not an owner-tier command", cmd)
		}
	}
	d, _, browser := confirmDevice(t)
	d.expectCode(browser, d.cmdClaims(browser, "somethingNew", `{}`), CodeConfirmationRequired)
}

// The phone's person must be able to tell a stranger's request from a
// controller that already has access, and their own phone from another.
func TestConfirmationSaysWhoseAccessChanges(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	stranger := newTestCtl(t, "stranger")
	stranger.label = "phone"
	rc := d.claims(stranger, OpRequestAccess)
	rc.Enroll = stranger.enroll("")
	if r := d.final(d.send(stranger, rc), rc); r.Code != "" {
		t.Fatalf("requestAccess: %+v", r)
	}
	ask := func(cmd, req string) confirmationView {
		d.advance(confirmationInterval)
		d.expectCode(browser, d.cmdClaims(browser, cmd, req), CodeConfirmationRequired)
		return d.questions(phone)[0]
	}
	if q := ask(CmdApproveController, `{"ctl":"`+stranger.ctl+`","role":"controller"}`); q.Target != "phone" || q.TargetSelf || q.Code != d.a.approvalCode(stranger.ctl) {
		t.Fatalf("pending: %+v", q)
	}
	if q := ask(CmdRevokeController, `{"ctl":"`+browser.ctl+`x"}`); q.Target != "" || q.TargetSelf || q.Code != "" {
		t.Fatalf("nobody known: %+v", q)
	}
	if q := ask(CmdRegisterController, registerReq(t, newTestCtl(t, "new"), RoleController, "")); q.Target != "" || q.Code != "" {
		t.Fatalf("new controller: %+v", q)
	}
}

func TestConfirmationSurvivesNoClockStepBack(t *testing.T) {
	d, phone, browser := confirmDevice(t)
	ask := func() RequestClaims { return d.cmdClaims(browser, "factoryReset", `{}`) }
	d.expectCode(browser, ask(), CodeConfirmationRequired)
	d.expectOK(phone, d.answer(phone, d.questions(phone)[0].ID, "true"))
	d.advance(-7200)
	d.expectCode(browser, ask(), CodeConfirmationRequired)
}
