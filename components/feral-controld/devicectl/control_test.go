package devicectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	constants "github.com/feral-file/ffos-user/components/feral-controld/constant"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/otagate"
	"github.com/feral-file/ffos-user/components/feral-controld/setupui"
	"github.com/feral-file/ffos-user/components/feral-controld/state"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

func stateUnclaimed(t *testing.T) {
	t.Helper()
	sm := mocks.NewMockStateManager(gomock.NewController(t))
	sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{}).AnyTimes()
	state.InjectStateManagerForTesting(sm)
	t.Cleanup(state.ResetForTesting)
}

type fakeControl struct {
	fields    []string
	ok        bool
	enrolled  atomic.Bool
	retireErr error
	retired   atomic.Int32
	issued    atomic.Int32
	cleared   atomic.Int32
	protected bool
	owner     bool
	pins      []string
	// gone are the controllers that are no owner any more.
	gone map[string]bool
}

func (f *fakeControl) OwnerActive(ctl string) bool { return !f.gone[ctl] }

func (f *fakeControl) ClaimQRPins() ([]string, bool) { return f.pins, f.pins != nil }

func (f *fakeControl) ConnectAuthority(context.Context) (bool, bool) { return f.protected, f.owner }

func (f *fakeControl) ClearInvitation() { f.cleared.Add(1) }

func (f *fakeControl) ClaimQRFields() ([]string, time.Time, bool) {
	f.issued.Add(1)
	return f.fields, time.Now().Add(10 * time.Minute), f.ok
}
func (f *fakeControl) Enrolled() bool { return f.enrolled.Load() }
func (f *fakeControl) Retire() error {
	f.retired.Add(1)
	return f.retireErr
}

func TestFormatDeviceConnectURL_AppendsInvitation(t *testing.T) {
	got := formatDeviceConnectURL("FF1-X", "topic-abc", true, "main/stable", "1.2.3", "pairing", "inv", "pinsig", "pinenc", "gen")
	want := "https://link.feralfile.com/device_connect/FF1-X|topic-abc|true|main%2Fstable|1.2.3|pairing|inv|pinsig|pinenc|gen"
	assert.Equal(t, want, got)
	// Old parsers read indices 0, 1 and 3; the topic stays at index 1.
	assert.Equal(t, formatDeviceConnectURL("FF1-X", "topic-abc", true, "main/stable", "1.2.3", "pairing"),
		"https://link.feralfile.com/device_connect/FF1-X|topic-abc|true|main%2Fstable|1.2.3|pairing")
}

// The cross-language claim-QR vector (docs/ff1-control-v1.md §12) is built in
// the control package from the documented field list; this pins the
// production URL builder to the same bytes, so the string ff-app's parser is
// tested against is the string a device paints.
func TestFormatDeviceConnectURL_MatchesClaimQRFixture(t *testing.T) {
	raw, err := os.ReadFile("../control/testdata/fixtures/claim_qr.json")
	require.NoError(t, err)
	var fx struct {
		URL    string   `json:"url"`
		Fields []string `json:"fields"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	require.Len(t, fx.Fields, 14)
	f := fx.Fields
	got := formatDeviceConnectURL(f[0], f[1], f[2] == "true", strings.ReplaceAll(f[3], "%2F", "/"), f[4], f[5], f[6:]...)
	assert.Equal(t, fx.URL, got)
}

func TestClaimSettled_OwnerEnrolled(t *testing.T) {
	stateUnclaimed(t)
	fc := &fakeControl{}
	e := &executor{logger: zap.NewNop()}
	assert.False(t, e.claimSettled())
	e.SetControl(fc)
	assert.False(t, e.claimSettled())
	fc.enrolled.Store(true)
	assert.True(t, e.claimSettled(), "an enrolled owner must stop the auto loop repainting the topic QR")
}

// hideSpy records the states HideIfShowing was asked about (narratorSpy
// labels the claim QR "claim", so its own HideIfShowing cannot see claim_qr).
type hideSpy struct {
	*narratorSpy
	hidden []string
}

func (h *hideSpy) HideIfShowing(states ...string) { h.hidden = append(h.hidden, states...) }

func TestControlOwnerEnrolled_TakesClaimQRDown(t *testing.T) {
	spy := &hideSpy{narratorSpy: &narratorSpy{}}
	e := &executor{logger: zap.NewNop(), setupNarrator: spy}
	e.SetControl(&fakeControl{})
	e.enrollQR.Store(true)
	e.scheduleInvitationRefresh(time.Now().Add(time.Hour))
	e.ControlOwnerEnrolled()
	assert.False(t, e.enrollQR.Load())
	assert.Nil(t, e.invTimer)
	assert.Equal(t, []string{setupui.StateClaimQR}, spy.hidden)
}

// §5.5: after a release the invitation QR is painted (not automatic, so no
// overlay refuses it), SSH is closed and owner Tailscale is reset, all off
// the request goroutine.
func TestControlReleased_PaintsInvitationAndClosesAccess(t *testing.T) {
	sm := mocks.NewMockStateManager(gomock.NewController(t))
	sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{Claimed: true, TopicID: "topic"}).AnyTimes()
	state.InjectStateManagerForTesting(sm)
	t.Cleanup(state.ResetForTesting)

	ctrl := gomock.NewController(t)
	mockOS := mocks.NewMockOS(ctrl)
	mockOS.EXPECT().ReadFile(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
	mockOS.EXPECT().Remove(gomock.Any()).Return(nil).AnyTimes()
	mockOS.EXPECT().Stat(ownerTailscaleBin).Return(nil, nil)
	mockOS.EXPECT().Stat(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	// SSH is closed for everyone: the record of who opened it starts afresh.
	recordReset := make(chan struct{})
	mockOS.EXPECT().WriteFile(constants.SSH_OPENERS_FILE, []byte(nil), gomock.Any()).
		DoAndReturn(func(string, []byte, os.FileMode) error { close(recordReset); return nil })
	mockCmd := mocks.NewMockExecCmd(ctrl)
	mockCmd.EXPECT().CombinedOutput().Return(nil, nil).AnyTimes()
	mockExec := mocks.NewMockExec(ctrl)
	sshStopped, tailscaleReset := make(chan struct{}), make(chan struct{})
	mockExec.EXPECT().CommandContext(gomock.Any(), "sudo", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, args ...string) wrapper.ExecCmd {
			switch strings.Join(args, " ") {
			case "/bin/bash -c " + sshCloseCmd:
				close(sshStopped)
			case "timeout -k 5 60 " + ownerTailscaleBin + " reset":
				close(tailscaleReset)
			}
			return mockCmd
		}).AnyTimes()

	fc := &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	spy := &autoSpy{narratorSpy: &narratorSpy{}}
	e := &executor{logger: zap.NewNop(), setupNarrator: spy, os: mockOS, exec: mockExec, json: wrapper.NewJSON()}
	e.SetControl(fc)
	e.ControlReleased()
	for name, ch := range map[string]chan struct{}{"sshd stop": sshStopped, "tailscale reset": tailscaleReset, "record reset": recordReset} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not run", name)
		}
	}
	// Both run on one goroutine, the paint first, so it is done by now.
	assert.True(t, e.enrollQR.Load())
	assert.False(t, spy.automatic, "an automatic paint is refused while another overlay owns the screen")
	assert.Equal(t, []string{"claim"}, spy.calls)
	assert.Contains(t, spy.lastURL, "|i|s|e|g", "a claimed device's QR must carry the invitation")
	assert.Equal(t, int32(1), fc.issued.Load())
	e.stopInvitationRefresh()
}

// §5.5: removing an owner closes SSH and owner Tailscale only when that owner
// opened SSH, or when it is not known who did; the screen is left alone.
func TestControlOwnersRemoved_ClosesWhatTheRemovedOwnerOpened(t *testing.T) {
	for name, tc := range map[string]struct {
		record  []byte // nil: no record
		removed string
		closes  bool
	}{
		"the removed owner opened SSH": {[]byte("laptop\nphone\n"), "laptop", true},
		"another owner opened SSH":     {[]byte("phone\n"), "laptop", false},
		"nobody opened SSH":            {[]byte{}, "laptop", false},
		"not known who opened SSH":     {nil, "laptop", true},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockOS := mocks.NewMockOS(ctrl)
			if tc.record == nil {
				mockOS.EXPECT().ReadFile(constants.SSH_OPENERS_FILE).Return(nil, errors.New("absent"))
			} else {
				mockOS.EXPECT().ReadFile(constants.SSH_OPENERS_FILE).Return(tc.record, nil)
			}
			mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
			mockOS.EXPECT().Remove(constants.SSH_EXPIRES_FILE).Return(nil).AnyTimes()
			mockCmd := mocks.NewMockExecCmd(ctrl)
			mockCmd.EXPECT().CombinedOutput().Return(nil, nil).AnyTimes()
			mockExec := mocks.NewMockExec(ctrl)
			var mu sync.Mutex
			var ran []string
			tailscaleReset := make(chan struct{})
			if tc.closes {
				// The record starts afresh once SSH is closed for everyone.
				mockOS.EXPECT().WriteFile(constants.SSH_OPENERS_FILE, []byte(nil), gomock.Any()).Return(nil)
				mockOS.EXPECT().Stat(ownerTailscaleBin).Return(nil, nil)
				mockExec.EXPECT().CommandContext(gomock.Any(), "sudo", gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, args ...string) wrapper.ExecCmd {
						mu.Lock()
						defer mu.Unlock()
						ran = append(ran, strings.Join(args, " "))
						if args[0] == "timeout" {
							close(tailscaleReset)
						}
						return mockCmd
					}).AnyTimes()
			}
			spy := &narratorSpy{}
			e := &executor{logger: zap.NewNop(), setupNarrator: spy, os: mockOS, exec: mockExec, json: wrapper.NewJSON()}
			e.ControlOwnersRemoved([]string{tc.removed})
			if tc.closes {
				select {
				case <-tailscaleReset:
				case <-time.After(5 * time.Second):
					t.Fatal("owner Tailscale was not reset")
				}
				mu.Lock()
				assert.Contains(t, ran, "/bin/bash -c "+sshCloseCmd, "sshd stops and open sessions end")
				mu.Unlock()
			} else if prev, done := e.sshTurn(); prev != nil {
				// The decision is made inside the SSH turn: wait it out. The
				// mocks fail the test on any command or write.
				<-prev
				done()
			}
			assert.Empty(t, spy.calls, "an owned device shows no code")
		})
	}
}

// The owner that opens SSH is recorded before it opens, so its removal can
// close it (§5.5). Nothing is written while there is no record.
func TestSshAccess_RecordsWhoOpensIt(t *testing.T) {
	owner := control.WithPrincipal(context.Background(), control.Principal{ControllerID: "laptop", Role: control.RoleOwner})
	for name, tc := range map[string]struct {
		record []byte
		writes []byte
	}{
		"added to the record":   {[]byte("phone\n"), []byte("phone\nlaptop\n")},
		"already in the record": {[]byte("laptop\n"), nil},
		"no record":             {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockOS := mocks.NewMockOS(ctrl)
			if tc.record == nil {
				mockOS.EXPECT().ReadFile(constants.SSH_OPENERS_FILE).Return(nil, errors.New("absent"))
			} else {
				mockOS.EXPECT().ReadFile(constants.SSH_OPENERS_FILE).Return(tc.record, nil)
			}
			if tc.writes != nil {
				mockOS.EXPECT().WriteFile(constants.SSH_OPENERS_FILE, tc.writes, gomock.Any()).Return(nil)
			}
			e := &executor{logger: zap.NewNop(), os: mockOS}
			require.NoError(t, e.noteSshOpener(owner))
			// A plaintext sender has no name to record.
			require.NoError(t, e.noteSshOpener(context.Background()))
		})
	}
}

// An sshAccess admitted before its sender's removal may reach its turn after
// it, however long it waited: it is refused, or SSH would open for an owner
// nobody removes again. The mocks fail the test on any write or command.
func TestSshAccess_RefusedForAnOwnerRemovedMeanwhile(t *testing.T) {
	ctrl := gomock.NewController(t)
	e := &executor{logger: zap.NewNop(), os: mocks.NewMockOS(ctrl), exec: mocks.NewMockExec(ctrl), json: wrapper.NewJSON()}
	e.SetControl(&fakeControl{gone: map[string]bool{"laptop": true}})
	laptop := control.WithPrincipal(context.Background(), control.Principal{ControllerID: "laptop", Role: control.RoleOwner})
	_, err := e.setSshAccessInOrder(laptop, []byte(`{"enabled":true,"publicKey":"ssh-ed25519 AAAA"}`))
	require.ErrorContains(t, err, "was removed")
}

func TestRefreshInvitationQR_OnlyWhileShowing(t *testing.T) {
	stateUnclaimed(t)
	fc := &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	spy := &narratorSpy{}
	e := &executor{logger: zap.NewNop(), setupNarrator: spy}
	e.SetControl(fc)
	// Nothing on screen: no invitation is minted.
	e.refreshInvitationQR()
	assert.Equal(t, int32(0), fc.issued.Load())
	// Enrolled meanwhile: nothing either.
	spy.calls = append(spy.calls, "claim")
	fc.enrolled.Store(true)
	e.refreshInvitationQR()
	assert.Equal(t, int32(0), fc.issued.Load())
	e.stopInvitationRefresh()
}

func TestFactoryReset_FailsWhenControlRetirementFails(t *testing.T) {
	fc := &fakeControl{retireErr: errors.New("ebusy")}
	e := &executor{logger: zap.NewNop()}
	e.SetControl(fc)
	_, err := e.factoryReset(context.Background())
	require.Error(t, err)
	assert.Equal(t, int32(1), fc.retired.Load())
	assert.False(t, e.ResetStaged(), "a refused reset must release the latch")
}

// Review F6: the invitation never outlives the QR that carried it.
func TestInvitationClearedWhenItsQRGoes(t *testing.T) {
	stateUnclaimed(t)
	// show:false (cloud ended pairing).
	fc := &fakeControl{}
	e := &executor{logger: zap.NewNop(), setupNarrator: &narratorSpy{}}
	e.SetControl(fc)
	_, err := e.showPairingQRCodeInProcess(context.Background(), false)
	require.NoError(t, err)
	assert.Equal(t, int32(1), fc.cleared.Load(), "show:false must clear the invitation")

	// Another narration took the panel: the watch clears it.
	fc = &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	spy := &narratorSpy{calls: []string{"claim", "ready"}}
	e = &executor{logger: zap.NewNop(), setupNarrator: spy}
	e.SetControl(fc)
	e.scheduleInvitationRefresh(time.Now().Add(10 * time.Minute))
	e.refreshInvitationQR()
	assert.Equal(t, int32(1), fc.cleared.Load(), "a replaced QR must clear the invitation")
	assert.Nil(t, e.invTimer, "the watch stops once the invitation is cleared")

	// Still showing and not yet due: re-armed, nothing minted or cleared.
	fc = &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	spy = &narratorSpy{calls: []string{"claim"}}
	e = &executor{logger: zap.NewNop(), setupNarrator: spy}
	e.SetControl(fc)
	e.scheduleInvitationRefresh(time.Now().Add(10 * time.Minute))
	e.refreshInvitationQR()
	assert.Equal(t, int32(0), fc.cleared.Load())
	assert.Equal(t, int32(0), fc.issued.Load())
	assert.NotNil(t, e.invTimer)
	e.stopInvitationRefresh()
}

func TestInvitationWatchIsBounded(t *testing.T) {
	e := &executor{logger: zap.NewNop()}
	e.scheduleInvitationRefresh(time.Now().Add(10 * time.Minute))
	defer e.stopInvitationRefresh()
	require.NotNil(t, e.invTimer)
	// The watch fires no later than invitationWatchInterval, so a QR taken
	// down by another narration voids its invitation within that bound.
	assert.LessOrEqual(t, invitationWatchInterval, 15*time.Second)
}

// Review F6: a legacy claim (connect) takes the claim QR down, and with it
// the invitation.
func TestConnectClaimClearsInvitation(t *testing.T) {
	ctrl := gomock.NewController(t)
	sm := mocks.NewMockStateManager(ctrl)
	state.InjectStateManagerForTesting(sm)
	t.Cleanup(state.ResetForTesting)
	sm.EXPECT().GetState().Return(&state.State{}).AnyTimes()
	sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{}).AnyTimes()
	sm.EXPECT().SetConnectedDevice(gomock.Any()).Return(nil)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockPlayer.EXPECT().Send(gomock.Any()).Return(nil, errors.New("player not connected")).AnyTimes()

	fc := &fakeControl{}
	e := &executor{logger: zap.NewNop(), setupNarrator: &narratorSpy{}, json: wrapper.NewJSON(), player: mocks.CommandSender{Player: mockPlayer}}
	e.SetControl(fc)
	_, err := e.connect(context.Background(), []byte(`{"clientDevice":{"device_id":"phone-1","device_name":"Phone","platform":1},"primaryAddress":"192.168.1.50"}`))
	require.NoError(t, err)
	assert.Equal(t, int32(1), fc.cleared.Load())
}

// §7.1: connect is controller tier, but under the protocol only an owner
// claims or rebinds. A non-owner connect to a claimed device is a no-op ok;
// one to an unclaimed device is refused; an owner claims as before.
func TestConnectUnderControl_OnlyOwnerClaims(t *testing.T) {
	args := []byte(`{"clientDevice":{"device_id":"phone-2","device_name":"Phone 2","platform":1},"primaryAddress":"192.168.1.51"}`)
	setup := func(t *testing.T, claimed bool) (*executor, *mocks.MockStateManager) {
		ctrl := gomock.NewController(t)
		sm := mocks.NewMockStateManager(ctrl)
		state.InjectStateManagerForTesting(sm)
		t.Cleanup(state.ResetForTesting)
		sm.EXPECT().GetState().Return(&state.State{}).AnyTimes()
		sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{Claimed: claimed}).AnyTimes()
		mockPlayer := mocks.NewMockPlayer(ctrl)
		mockPlayer.EXPECT().Send(gomock.Any()).Return(nil, errors.New("player not connected")).AnyTimes()
		return &executor{logger: zap.NewNop(), setupNarrator: &narratorSpy{}, json: wrapper.NewJSON(), player: mocks.CommandSender{Player: mockPlayer}}, sm
	}

	t.Run("claimed, non-owner: ok, nothing written", func(t *testing.T) {
		e, _ := setup(t, true) // no SetConnectedDevice expected
		e.SetControl(&fakeControl{protected: true})
		res, err := e.connect(context.Background(), args)
		require.NoError(t, err)
		assert.Equal(t, CmdOK, res)
	})
	t.Run("unclaimed, non-owner: refused", func(t *testing.T) {
		e, _ := setup(t, false)
		e.SetControl(&fakeControl{protected: true})
		_, err := e.connect(context.Background(), args)
		require.Error(t, err)
	})
	t.Run("unclaimed, owner: claims", func(t *testing.T) {
		e, sm := setup(t, false)
		sm.EXPECT().SetConnectedDevice(gomock.Any()).Return(nil)
		e.SetControl(&fakeControl{protected: true, owner: true})
		_, err := e.connect(context.Background(), args)
		require.NoError(t, err)
	})
	t.Run("legacy: unchanged", func(t *testing.T) {
		e, sm := setup(t, true)
		sm.EXPECT().SetConnectedDevice(gomock.Any()).Return(nil)
		e.SetControl(&fakeControl{})
		_, err := e.connect(context.Background(), args)
		require.NoError(t, err)
	})
}

// autoSpy records whether a claim paint asked for automatic priority.
type autoSpy struct {
	*narratorSpy
	automatic bool
}

func (a *autoSpy) ShowClaimQRAutomatic(url, name string) {
	a.automatic = true
	a.narratorSpy.ShowClaimQRAutomatic(url, name)
}

// refusingSpy refuses automatic claim paints, like setupui does while
// another overlay owns the screen.
type refusingSpy struct{ *narratorSpy }

func (r *refusingSpy) ShowClaimQRAutomatic(string, string) {}

// Review N4d: an invitation is minted for a paint, and voided at once when
// the paint did not take.
func TestRefusedPaintVoidsInvitation(t *testing.T) {
	stateUnclaimed(t)
	ctrl := gomock.NewController(t)
	mockOS := mocks.NewMockOS(ctrl)
	mockOS.EXPECT().ReadFile(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
	mockOS.EXPECT().Stat(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()

	fc := &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	e := &executor{logger: zap.NewNop(), setupNarrator: &refusingSpy{&narratorSpy{}}, os: mockOS, json: wrapper.NewJSON()}
	e.SetControl(fc)
	e.paintClaimQRWithInvitation(context.Background(), true)
	assert.Equal(t, int32(1), fc.issued.Load())
	// One clear before the paint (nothing on screen: any old invitation goes,
	// review I3) and one after it (the refused paint voids what it minted).
	assert.Equal(t, int32(2), fc.cleared.Load(), "a refused paint must void the invitation it minted")
	assert.Nil(t, e.invTimer)

	// A paint that takes keeps it.
	fc = &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	e = &executor{logger: zap.NewNop(), setupNarrator: &narratorSpy{}, os: mockOS, json: wrapper.NewJSON()}
	e.SetControl(fc)
	e.paintClaimQRWithInvitation(context.Background(), true)
	assert.Equal(t, int32(1), fc.cleared.Load(), "only the pre-paint clear; the painted invitation stays")
	e.stopInvitationRefresh()
}

// Review I3: repainting the claim QR after another narration replaced it
// voids the old invitation first, so the repaint mints a new one even
// inside the 15 s watch window.
func TestRepaintAfterReplacementMintsNewInvitation(t *testing.T) {
	stateUnclaimed(t)
	ctrl := gomock.NewController(t)
	mockOS := mocks.NewMockOS(ctrl)
	mockOS.EXPECT().ReadFile(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
	mockOS.EXPECT().Stat(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	fc := &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
	spy := &narratorSpy{calls: []string{"claim", "ready"}} // replaced by another narration
	e := &executor{logger: zap.NewNop(), setupNarrator: spy, os: mockOS, json: wrapper.NewJSON()}
	e.SetControl(fc)
	e.paintClaimQRWithInvitation(context.Background(), false)
	assert.Equal(t, int32(1), fc.cleared.Load(), "the replaced QR's invitation must be voided before the repaint")
	assert.Equal(t, int32(1), fc.issued.Load())
	e.stopInvitationRefresh()
}

// §11/§14.1: a claim QR with no invitation (claimed device, or the
// invitation refused) still carries the pins, with an empty <inv>, so a new
// controller pins from the screen rather than from the network.
func TestClaimURLCarriesPinsWithoutInvitation(t *testing.T) {
	ctrl := gomock.NewController(t)
	sm := mocks.NewMockStateManager(ctrl)
	sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{Claimed: true, TopicID: "topic-abc"}).AnyTimes()
	state.InjectStateManagerForTesting(sm)
	t.Cleanup(state.ResetForTesting)
	mockOS := mocks.NewMockOS(ctrl)
	mockOS.EXPECT().ReadFile(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
	mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
	mockOS.EXPECT().Stat(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()

	fc := &fakeControl{pins: []string{"", "pinsig", "pinenc", "gen"}}
	e := &executor{logger: zap.NewNop(), setupNarrator: &narratorSpy{}, os: mockOS, json: wrapper.NewJSON()}
	e.SetControl(fc)
	got := e.buildDeviceConnectURL(context.Background())
	assert.True(t, strings.HasSuffix(got, "|topic-abc|true|||pairing||pinsig|pinenc|gen"), got)
	assert.Equal(t, int32(0), fc.issued.Load(), "a claimed device without purpose enroll mints no invitation")
}

// Review round 4 L5: a show=true admitted while the device had no owner
// must not paint the topic-carrying claim QR when an owner enrolls while the
// pre-claim gate runs.
func TestShowPairingQRDoesNotPaintAfterEnrollmentDuringGate(t *testing.T) {
	run := func(t *testing.T, enrollDuringGate bool) []string {
		ctrl := gomock.NewController(t)
		sm := mocks.NewMockStateManager(ctrl)
		state.InjectStateManagerForTesting(sm)
		t.Cleanup(state.ResetForTesting)
		sm.EXPECT().GetState().Return(&state.State{Relayer: &state.RelayerState{TopicID: "topic-abc"}}).AnyTimes()
		sm.EXPECT().ClaimSnapshot().Return(state.ClaimInfo{TopicID: "topic-abc", TopicReady: true}).AnyTimes()
		mockOS := mocks.NewMockOS(ctrl)
		mockOS.EXPECT().ReadFile(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()
		mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
		mockOS.EXPECT().Stat(gomock.Any()).Return(nil, errors.New("absent")).AnyTimes()

		fc := &fakeControl{fields: []string{"i", "s", "e", "g"}, ok: true}
		mockHTTP := mocks.NewMockHTTPClient(ctrl)
		mockHTTP.EXPECT().NewRequest(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(method, url string, body io.Reader) (*http.Request, error) {
				return http.NewRequest(method, url, body)
			}).AnyTimes()
		mockHTTP.EXPECT().Do(gomock.Any()).DoAndReturn(func(*http.Request) (*http.Response, error) {
			if enrollDuringGate {
				fc.enrolled.Store(true)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
				`{"min_runtime_version":"0.0.1","latest_version":"1.0.0"}`))}, nil
		}).AnyTimes()

		clk := &autoClaimClock{now: time.Unix(1_000_000, 0)}
		spy := &narratorSpy{}
		e := &executor{logger: zap.NewNop(), setupNarrator: spy, clock: clk, os: mockOS, json: wrapper.NewJSON(),
			otaGate: otagate.New(otagate.Deps{HTTP: mockHTTP, Clock: clk, Runner: fakeGateRunner{}, Config: &fakeGateConfig{}})}
		e.SetControl(fc)
		_, err := e.showPairingQRCodeInProcess(context.Background(), true)
		require.NoError(t, err)
		e.stopInvitationRefresh()
		return spy.calls
	}
	assert.Contains(t, run(t, false), "claim", "baseline: the gate passes and the QR paints")
	assert.NotContains(t, run(t, true), "claim", "an owner enrolled during the gate: no topic QR")
}

// SSH always ends: no duration, or one past the bound, gets the bound.
func TestSshTtlIsBounded(t *testing.T) {
	zero, hour, week := 0, 3600, 8*86400
	assert.Equal(t, maxSshTtlSeconds, normalizeSshTtlSeconds(nil))
	assert.Equal(t, maxSshTtlSeconds, normalizeSshTtlSeconds(&zero))
	assert.Equal(t, maxSshTtlSeconds, normalizeSshTtlSeconds(&week))
	assert.Equal(t, 3600, normalizeSshTtlSeconds(&hour))
}

// SSH that was open is opened again after a restart, until the time it was
// given; past that time, or without its key, it is closed and stays closed.
// The record of who opened it is left alone: it answers for Tailscale too.
func TestRestoreSshAccess(t *testing.T) {
	ahead := time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		record []byte // nil: no record
		key    bool
		opens  bool
		closes bool
	}{
		"time left":      {[]byte(strconv.FormatInt(ahead.Unix(), 10) + "\n"), true, true, false},
		"time ran out":   {[]byte(strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)), true, false, true},
		"key is gone":    {[]byte(strconv.FormatInt(ahead.Unix(), 10)), false, false, true},
		"unreadable":     {[]byte("soon"), true, false, true},
		"was never open": {nil, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockOS := mocks.NewMockOS(ctrl)
			if tc.record == nil {
				mockOS.EXPECT().ReadFile(constants.SSH_EXPIRES_FILE).Return(nil, errors.New("absent"))
			} else {
				mockOS.EXPECT().ReadFile(constants.SSH_EXPIRES_FILE).Return(tc.record, nil)
				if tc.key {
					mockOS.EXPECT().Stat(constants.SSH_AUTHORIZED_KEYS_FILE).Return(nil, nil)
				} else {
					mockOS.EXPECT().Stat(constants.SSH_AUTHORIZED_KEYS_FILE).Return(nil, errors.New("absent"))
				}
			}
			if tc.closes {
				mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
				mockOS.EXPECT().Remove(constants.SSH_EXPIRES_FILE).Return(nil)
			}
			mockCmd := mocks.NewMockExecCmd(ctrl)
			mockCmd.EXPECT().CombinedOutput().Return(nil, nil).AnyTimes()
			mockExec := mocks.NewMockExec(ctrl)
			var mu sync.Mutex
			var ran []string
			mockExec.EXPECT().CommandContext(gomock.Any(), "sudo", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, args ...string) wrapper.ExecCmd {
					mu.Lock()
					defer mu.Unlock()
					ran = append(ran, strings.Join(args, " "))
					return mockCmd
				}).AnyTimes()
			e := &executor{logger: zap.NewNop(), os: mockOS, exec: mockExec, json: wrapper.NewJSON()}
			e.RestoreSshAccess()
			prev, done := e.sshTurn()
			<-prev
			done()
			mu.Lock()
			defer mu.Unlock()
			all := strings.Join(ran, "\n")
			assert.Equal(t, tc.opens, slices.Contains(ran, "systemctl start sshd.service"), all)
			assert.Equal(t, tc.closes, slices.Contains(ran, "/bin/bash -c "+sshCloseCmd), all)
			if tc.opens {
				// The close is set to the recorded wall-clock time.
				assert.Contains(t, all, "--on-calendar "+ahead.UTC().Format("2006-01-02 15:04:05 UTC"))
			}
		})
	}
}

// SSH that cannot be opened, or given an end, is closed whole: a session
// may be open from before the request, its timer is cleared by then, and
// stopping sshd alone would leave it running.
func TestSshAccess_ClosesWholeWhenOpeningFails(t *testing.T) {
	for failing, want := range map[string]string{
		"systemctl start sshd.service": "failed to start SSH service",
		"systemd-run":                  "failed to schedule SSH disable",
	} {
		t.Run(failing, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockOS := mocks.NewMockOS(ctrl)
			mockOS.EXPECT().MkdirAll(gomock.Any(), gomock.Any()).Return(nil)
			mockOS.EXPECT().WriteFile(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			mockOS.EXPECT().IsNotExist(gomock.Any()).Return(true).AnyTimes()
			mockOS.EXPECT().Remove(constants.SSH_EXPIRES_FILE).Return(nil)
			var ran []string
			mockExec := mocks.NewMockExec(ctrl)
			mockExec.EXPECT().CommandContext(gomock.Any(), "sudo", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, args ...string) wrapper.ExecCmd {
					line := strings.Join(args, " ")
					ran = append(ran, line)
					cmd := mocks.NewMockExecCmd(ctrl)
					if strings.HasPrefix(line, failing) {
						cmd.EXPECT().CombinedOutput().Return(nil, errors.New("no"))
					} else {
						cmd.EXPECT().CombinedOutput().Return(nil, nil)
					}
					return cmd
				}).AnyTimes()
			e := &executor{logger: zap.NewNop(), os: mockOS, exec: mockExec, json: wrapper.NewJSON()}

			_, err := e.setSshAccess(context.Background(), []byte(`{"enabled":true,"publicKey":"ssh-ed25519 AAAA","ttlSeconds":60}`))
			assert.ErrorContains(t, err, want)
			assert.Equal(t, "/bin/bash -c "+sshCloseCmd, ran[len(ran)-1], strings.Join(ran, "\n"))
		})
	}
}
