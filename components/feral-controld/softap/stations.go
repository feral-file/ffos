package softap

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/mdlayher/genetlink"
	"github.com/mdlayher/netlink"
	"github.com/mdlayher/wifi"
	"go.uber.org/zap"
)

// StationCounter reports WHICH stations have joined the device's own
// access-point interface (associated AND past the WPA2 handshake) — their hardware addresses, lowercase colon-hex as
// net.HardwareAddr.String() renders them: the ground truth for "is the phone
// that attached to the setup hotspot still on it". The provisioning machine
// polls it while the screen shows the portal-address QR (feral-file#3515), so
// a phone that joined, probed, and left hands the screen back to the join QR
// within seconds instead of after the portal-silence backstop. It is the
// identities rather than a count because a second device on the hotspot
// (another phone, a laptop) would otherwise mask the first one leaving.
//
// ok is false when the station list is unknown: no interface is in AP mode
// (the hotspot is down or mid-teardown), the kernel query failed or timed
// out, or a previous query is still outstanding. Callers treat unknown as "no
// evidence", never as "nobody attached".
type StationCounter interface {
	AttachedStations(ctx context.Context) (macs []string, ok bool)
}

// errNoAPInterface marks a query that found no interface in AP mode.
var errNoAPInterface = errors.New("no wireless interface in AP mode")

// stationQuery is one open kernel session: stations runs the station dump,
// close releases the socket — and, called from another goroutine, unblocks a
// dump that is stuck in the kernel. The seam exists so the timeout and
// single-flight behavior below can be tested without a radio.
type stationQuery interface {
	stations() ([]string, error)
	close() error
}

// nl80211Stations reads the station list straight from the kernel over
// generic netlink (nl80211 GET_STATION dump). Chosen over the two obvious
// alternatives because of who controld runs as: the daemon is a user service
// (feralfile), the system bus policy denies that user every wpa_supplicant
// method AND signal (dbus-wpa_supplicant.conf, root only), and the image
// ships no `iw`. nl80211 reads need no privilege, so this works as-is —
// field-verified on FF1 (kernel 6.18) 2026-09-08.
type nl80211Stations struct {
	logger *zap.Logger
	open   func() (stationQuery, error)

	// busy is the single-flight guard: a query that outlived its ctx is
	// closed, but the goroutine running it returns only once the kernel
	// lets go, and a poll landing before then must not open a second
	// socket on top of it. Reported unknown instead — bounded at one
	// outstanding query no matter how the kernel behaves.
	mu   sync.Mutex
	busy bool
}

// NewNL80211StationCounter builds the netlink-backed counter.
func NewNL80211StationCounter(logger *zap.Logger) StationCounter {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &nl80211Stations{logger: logger, open: openNL80211}
}

// AttachedStations runs one query on its own goroutine and honors ctx: the
// netlink round trip is local and sub-millisecond, but the machine's loop
// must never inherit a stall from it. A query that outlives ctx is reported
// unknown AND closed — closing the socket unblocks the goroutine — and until
// that goroutine has returned, further calls report unknown without opening
// anything (review on 789e53d: overlapping timed-out queries accumulated
// goroutines and sockets across polls and re-raises).
func (s *nl80211Stations) AttachedStations(ctx context.Context) ([]string, bool) {
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		s.logger.Warn("softap: previous station query still outstanding; treating the station list as unknown")
		return nil, false
	}
	s.busy = true
	s.mu.Unlock()

	q, err := s.open()
	if err != nil {
		s.release()
		s.logger.Warn("softap: station query could not open nl80211; treating the station list as unknown", zap.Error(err))
		return nil, false
	}
	type result struct {
		macs []string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer s.release()
		macs, err := q.stations()
		// Idempotent with the timeout path's close: the second close of a
		// closed socket returns an error nobody needs.
		_ = q.close()
		done <- result{macs: macs, err: err}
	}()
	select {
	case <-ctx.Done():
		_ = q.close()
		s.logger.Warn("softap: station query outlived its deadline; closed it and treating the station list as unknown", zap.Error(ctx.Err()))
		return nil, false
	case r := <-done:
		if r.err != nil {
			if !errors.Is(r.err, errNoAPInterface) {
				s.logger.Warn("softap: station query failed; treating the station list as unknown", zap.Error(r.err))
			}
			return nil, false
		}
		return r.macs, true
	}
}

func (s *nl80211Stations) release() {
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
}

// nl80211Query wraps one wifi.Client, for the interface list, and one generic
// netlink connection, for the station dump. Fresh sockets per query (a socket
// open is cheap next to the 2 s poll cadence) keeps the timeout path simple:
// close it and forget it, no shared connection to recover.
type nl80211Query struct {
	c      *wifi.Client
	g      *genetlink.Conn
	family genetlink.Family
}

func openNL80211() (stationQuery, error) {
	c, err := wifi.New()
	if err != nil {
		return nil, err
	}
	g, err := genetlink.Dial(nil)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	family, err := g.GetFamily("nl80211")
	if err != nil {
		_, _ = c.Close(), g.Close()
		return nil, err
	}
	return &nl80211Query{c: c, g: g, family: family}, nil
}

func (q *nl80211Query) close() error { return errors.Join(q.c.Close(), q.g.Close()) }

// stations returns the hardware addresses of the stations that joined the
// first interface in AP mode — NetworkManager flips the device's one radio to
// AP for the hotspot, so "the AP interface" is unambiguous on FF1.
func (q *nl80211Query) stations() ([]string, error) {
	ifis, err := q.c.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, ifi := range ifis {
		if ifi.Type != wifi.InterfaceTypeAP || ifi.Name == "" {
			continue
		}
		return q.joined(ifi.Index)
	}
	return nil, errNoAPInterface
}

// The nl80211 numbers joined needs (linux/nl80211.h; a stable kernel ABI).
// Written out because x/sys/unix defines them on Linux only and this package
// also builds and tests on developer machines.
const (
	nl80211CmdGetStation  = 17
	nl80211AttrIfindex    = 3
	nl80211AttrMAC        = 6
	nl80211AttrStaInfo    = 21
	nl80211StaInfoFlags   = 17 // struct nl80211_sta_flag_update {u32 mask, set}
	nl80211StaFlagAuthBit = 1 << 1
)

// joined dumps the stations of one interface. Asked directly because the wifi
// package's StationInfo does not expose the station flags, and they matter: a
// phone that remembers an earlier hotspot password is listed for a few
// seconds on every attempt, until its handshake fails.
func (q *nl80211Query) joined(ifindex int) ([]string, error) {
	ae := netlink.NewAttributeEncoder()
	ae.Uint32(nl80211AttrIfindex, uint32(ifindex)) //nolint:gosec // a kernel interface index
	data, err := ae.Encode()
	if err != nil {
		return nil, err
	}
	msgs, err := q.g.Execute(genetlink.Message{
		Header: genetlink.Header{Command: nl80211CmdGetStation, Version: q.family.Version},
		Data:   data,
	}, q.family.ID, netlink.Request|netlink.Dump)
	if err != nil {
		return nil, err
	}
	macs := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		mac, ok, err := joinedStation(msg.Data)
		if err != nil {
			return nil, err
		}
		if ok {
			macs = append(macs, mac)
		}
	}
	return macs, nil
}

// joinedStation reads one station of the dump. ok is false for a station the
// kernel says has not completed the handshake. A driver that does not report
// the flag at all leaves the station listed, as before the flag was read.
func joinedStation(data []byte) (mac string, ok bool, err error) {
	ad, err := netlink.NewAttributeDecoder(data)
	if err != nil {
		return "", false, err
	}
	ok = true
	for ad.Next() {
		switch ad.Type() {
		case nl80211AttrMAC:
			mac = net.HardwareAddr(ad.Bytes()).String()
		case nl80211AttrStaInfo:
			ad.Nested(func(info *netlink.AttributeDecoder) error {
				for info.Next() {
					b := info.Bytes()
					if info.Type() != nl80211StaInfoFlags || len(b) < 8 {
						continue
					}
					mask, set := binary.NativeEndian.Uint32(b), binary.NativeEndian.Uint32(b[4:])
					ok = mask&nl80211StaFlagAuthBit == 0 || set&nl80211StaFlagAuthBit != 0
				}
				return nil
			})
		}
	}
	if err := ad.Err(); err != nil {
		return "", false, err
	}
	return mac, ok && mac != "", nil
}

// procNetARP is the kernel's IPv4 neighbor table. A package var so a test can
// point it at a fixture.
var procNetARP = "/proc/net/arp"

// arpComplete is ATF_COM in the table's Flags column: the entry's hardware
// address is resolved. An incomplete entry (0x0) carries a placeholder
// address that matches no station, so it must never be read as an answer.
const arpComplete = 0x2

// NeighborMAC resolves the IPv4 address a portal request came from to the
// station address the AP sees, so the station poll can ask whether THAT phone
// is still associated rather than whether anyone is (feral-file#3515). The
// table is populated by the hotspot's own DHCP handshake and the request
// itself, so the entry is normally there by the time the first probe lands —
// and when it is not, the caller falls back to the aggregate until it is.
//
// Reading /proc/net/arp needs no privilege, which matters: controld runs as
// the feralfile user, locked out of every wpa_supplicant D-Bus method, and
// the image ships no `ip`/`arp` binary. Lines are "IP address, HW type,
// Flags, HW address, Mask, Device" after one header line.
func NeighborMAC(ip string) (string, bool) {
	if ip == "" {
		return "", false
	}
	f, err := os.Open(procNetARP)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for first := true; sc.Scan(); first = false {
		if first {
			continue // the column header
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 || fields[0] != ip {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 32)
		if err != nil || flags&arpComplete == 0 {
			continue
		}
		return strings.ToLower(fields[3]), true
	}
	return "", false
}
