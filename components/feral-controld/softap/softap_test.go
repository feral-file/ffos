package softap

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// scriptedExec fakes wrapper.Exec.
type scriptedExec struct {
	mu    sync.Mutex
	calls [][]string
	reply func(argv []string) ([]byte, error)
}

type execFunc func(context.Context, string, ...string) wrapper.ExecCmd

func (f execFunc) CommandContext(ctx context.Context, name string, arg ...string) wrapper.ExecCmd {
	return f(ctx, name, arg...)
}

type scriptedCmd struct {
	out            []byte
	err            error
	combinedOutput func() ([]byte, error)
}

func (c scriptedCmd) String() string          { return "scripted" }
func (c scriptedCmd) Run() error              { return c.err }
func (c scriptedCmd) Start() error            { return c.err }
func (c scriptedCmd) Wait() error             { return c.err }
func (c scriptedCmd) Output() ([]byte, error) { return c.out, c.err }
func (c scriptedCmd) CombinedOutput() ([]byte, error) {
	if c.combinedOutput != nil {
		return c.combinedOutput()
	}
	return c.out, c.err
}
func (c scriptedCmd) Pid() int         { return 0 }
func (c scriptedCmd) Terminate() error { return nil }

func (e *scriptedExec) CommandContext(_ context.Context, name string, arg ...string) wrapper.ExecCmd {
	argv := append([]string{name}, arg...)
	e.mu.Lock()
	e.calls = append(e.calls, argv)
	e.mu.Unlock()
	out, err := e.reply(argv)
	return scriptedCmd{out: out, err: err}
}

func (e *scriptedExec) recorded() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type fakeExitError struct{ msg string }

func (e fakeExitError) Error() string { return e.msg }

func newBackend(id string, reply func(argv []string) ([]byte, error)) (*nmBackend, *scriptedExec) {
	exec := &scriptedExec{reply: reply}
	b := NewNetworkManager(exec, zap.NewNop(), "", func() (string, error) {
		return id, nil
	}).(*nmBackend)
	return b, exec
}

// --- credentials -------------------------------------------------------------

// Every raise has a new password, so a phone from an earlier setup cannot
// re-join by itself; keepPassword is for the phone retrying a failed join.
func TestUpPasswordIsNewUnlessKept(t *testing.T) {
	b, _ := newBackend("a1b2c3", func([]string) ([]byte, error) { return nil, nil })
	up := func(keep bool) string {
		t.Helper()
		info, err := b.Up(context.Background(), keep)
		require.NoError(t, err)
		require.Regexp(t, "^[0-9]{8}$", info.PSK) // WPA2 minimum, digits only
		return info.PSK
	}
	first := up(true) // nothing to keep yet
	assert.Equal(t, first, up(true))
	second := up(false)
	assert.NotEqual(t, first, second) // equal once in 10^8 runs
	assert.Equal(t, second, up(true))
}

// TestUpFailsWhenCleanupFails: `device wifi hotspot` always CREATES a profile,
// so proceeding past a failed pre-create cleanup stacks a same-name duplicate
// and breaks the "con-name pins exactly one profile" assumption Down/Status
// rely on. A failed cleanup must abort the raise before the create runs.
func TestUpFailsWhenCleanupFails(t *testing.T) {
	b, exec := newBackend("a1b2c3", func(argv []string) ([]byte, error) {
		if len(argv) > 2 && argv[1] == "connection" && argv[2] == "delete" {
			return []byte("Error: Connection deletion failed"), fakeExitError{msg: "exit status 1"}
		}
		return nil, nil
	})

	_, err := b.Up(context.Background(), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cleanup of existing")
	for _, call := range exec.recorded() {
		assert.NotContains(t, strings.Join(call, " "), "device wifi hotspot",
			"hotspot create must not run after a failed cleanup")
	}
}

// TestUpFailureErrorNeverContainsPSK: hotspot creation passes the WPA2 PSK on
// the nmcli command line, and run() folds args + captured output into its
// error, which callers log. A failed raise must redact the key from both.
func TestUpFailureErrorNeverContainsPSK(t *testing.T) {
	var psk string
	b, _ := newBackend("a1b2c3", func(argv []string) ([]byte, error) {
		if argv[1] == "connection" {
			return nil, nil // pre-create cleanup Down succeeds
		}
		// nmcli error output can echo the offending command line, PSK included.
		psk = argv[len(argv)-1]
		return []byte("Error: hotspot create failed for password " + psk),
			fakeExitError{msg: "exit status 1"}
	})

	_, err := b.Up(context.Background(), false)
	require.Error(t, err)
	require.NotEmpty(t, psk)
	assert.NotContains(t, err.Error(), psk, "PSK must never appear in the error: %s", err)
	assert.Contains(t, err.Error(), "[redacted]")
}

func TestSSID(t *testing.T) {
	for hostname, want := range map[string]string{
		"  a1b2c3  ":   "FF1-a1b2c3",   // whitespace trimmed from /etc/hostname
		"FF1-8EVTK3RE": "FF1-8EVTK3RE", // provisioned hostnames carry the prefix
	} {
		b, _ := newBackend(hostname, nil)
		ssid, err := b.ssid()
		require.NoError(t, err)
		assert.Equal(t, want, ssid)
	}
}

func TestSSIDEmptyHostname(t *testing.T) {
	b, _ := newBackend("   ", nil)
	_, err := b.ssid()
	require.Error(t, err)
}

func TestSSIDHostnameReadError(t *testing.T) {
	exec := &scriptedExec{reply: func(argv []string) ([]byte, error) { return nil, nil }}
	b := NewNetworkManager(exec, zap.NewNop(), "", func() (string, error) {
		return "", assert.AnError
	}).(*nmBackend)
	_, err := b.Up(context.Background(), false)
	require.Error(t, err)
}

// --- Up ----------------------------------------------------------------------

func TestUp(t *testing.T) {
	b, exec := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("Hotspot active"), nil
	})
	info, err := b.Up(context.Background(), false)
	require.NoError(t, err)
	assert.Equal(t, "FF1-a1b2c3d4e5f6", info.SSID)
	// The address lookup is NOT part of Up: beacons are live the moment nmcli
	// returns, and anything between here and the portal's net.Listen widens
	// the window where a captive probe gets a RST (see Backend.PortalURL).
	assert.Empty(t, info.PortalURL)

	// Replace-not-stack: the raise pre-deletes any same-name profile so a
	// leftover from an ungraceful previous run can never become a duplicate.
	calls := exec.recorded()
	require.Len(t, calls, 2)
	assert.Equal(t, []string{"nmcli", "connection", "delete", ProfileName}, calls[0])
	call := strings.Join(calls[1], " ")
	assert.Contains(t, call, "device wifi hotspot")
	assert.Contains(t, call, "con-name "+ProfileName)
	assert.Contains(t, call, "ssid FF1-a1b2c3d4e5f6")
	assert.Contains(t, call, "password "+info.PSK)
}

func TestPortalURLReadsActiveAddress(t *testing.T) {
	b, exec := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("10.42.0.1/24\n"), nil
	})
	assert.Equal(t, "http://10.42.0.1", b.PortalURL(context.Background()))
	require.Len(t, exec.recorded(), 1)
	assert.Equal(t, []string{"nmcli", "-g", "IP4.ADDRESS", "connection", "show", "id", ProfileName},
		exec.recorded()[0])
}

func TestPortalURLOmittedWhenActiveAddressIsUnavailable(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("not-an-address\n"), nil
	})
	assert.Empty(t, b.PortalURL(context.Background()))
}

func TestPortalURLBoundsBlockingLookup(t *testing.T) {
	addressStarted := make(chan struct{})
	var startOnce sync.Once
	exec := &scriptedExec{reply: func(argv []string) ([]byte, error) {
		return nil, nil
	}}
	execCommandContext := exec.CommandContext
	b := NewNetworkManager(execFunc(func(ctx context.Context, name string, arg ...string) wrapper.ExecCmd {
		if len(arg) > 1 && arg[0] == "-g" && arg[1] == "IP4.ADDRESS" {
			return scriptedCmd{combinedOutput: func() ([]byte, error) {
				startOnce.Do(func() { close(addressStarted) })
				<-ctx.Done()
				return nil, ctx.Err()
			}}
		}
		return execCommandContext(ctx, name, arg...)
	}), zap.NewNop(), "", func() (string, error) {
		return "a1b2c3d4e5f6", nil
	}).(*nmBackend)
	b.portalURLTimeout = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan string, 1)
	go func() {
		done <- b.PortalURL(ctx)
	}()

	select {
	case url := <-done:
		assert.Empty(t, url)
		assert.NoError(t, ctx.Err(), "the lookup timeout must not cancel the provisioning context")
	case <-time.After(time.Second):
		cancel()
		t.Fatal("PortalURL remained blocked on optional portal-address discovery")
	}
	select {
	case <-addressStarted:
	default:
		t.Fatal("portal-address lookup was not attempted")
	}
}

func TestPortalURLSelectsFirstUsableActiveIPv4Address(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("garbage\n127.0.0.1/8\n10.42.7.1/24\n10.42.8.1/24\n"), nil
	})
	assert.Equal(t, "http://10.42.7.1", b.PortalURL(context.Background()))
}

func TestUpWithIface(t *testing.T) {
	exec := &scriptedExec{reply: func(argv []string) ([]byte, error) { return nil, nil }}
	b := NewNetworkManager(exec, zap.NewNop(), "wlan0", func() (string, error) {
		return "a1b2c3d4e5f6", nil
	}).(*nmBackend)
	_, err := b.Up(context.Background(), false)
	require.NoError(t, err)
	assert.Contains(t, strings.Join(exec.recorded()[1], " "), "ifname wlan0")
}

func TestUpFailure(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("Error: no wifi device"), fakeExitError{msg: "exit status 1"}
	})
	_, err := b.Up(context.Background(), false)
	require.Error(t, err)
}

// --- Down --------------------------------------------------------------------

func TestDown(t *testing.T) {
	b, exec := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("successfully deleted"), nil
	})
	require.NoError(t, b.Down(context.Background()))
	assert.Equal(t, []string{"nmcli", "connection", "delete", ProfileName}, exec.recorded()[0])
}

func TestDownIdempotentWhenMissing(t *testing.T) {
	// nmcli reports the profile is gone; Down must treat that as success.
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("Error: unknown connection 'ff1-softap'."),
			fakeExitError{msg: "exit status 10"}
	})
	require.NoError(t, b.Down(context.Background()))
}

func TestDownPropagatesRealError(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("Error: NetworkManager is not running"),
			fakeExitError{msg: "exit status 8"}
	})
	require.Error(t, b.Down(context.Background()))
}

// --- Status ------------------------------------------------------------------

func TestStatusActive(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("preconfigured\n" + ProfileName + "\nEth0\n"), nil
	})
	st, err := b.Status(context.Background())
	require.NoError(t, err)
	assert.True(t, st.Active)
	assert.Equal(t, "FF1-a1b2c3d4e5f6", st.SSID)
}

func TestStatusInactive(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return []byte("preconfigured\nEth0\n"), nil
	})
	st, err := b.Status(context.Background())
	require.NoError(t, err)
	assert.False(t, st.Active)
	assert.Empty(t, st.SSID)
}

func TestStatusQueryError(t *testing.T) {
	b, _ := newBackend("a1b2c3d4e5f6", func(argv []string) ([]byte, error) {
		return nil, fakeExitError{msg: "exit status 8"}
	})
	_, err := b.Status(context.Background())
	require.Error(t, err)
}
