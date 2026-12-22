package workfiles

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/overlay"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

const (
	// KindQR and KindUnavailable are the overlay controller kinds owned by
	// workfiles, routed by prefix "workfiles:".
	KindQR          overlay.Kind = "workfiles:qr"
	KindUnavailable overlay.Kind = "workfiles:unavailable"

	playerOverlayOwner = "work_files"
)

// OverlayPayload carries the fields sent to feral-display's work_files overlay.
type OverlayPayload struct {
	URL        string
	Title      string
	Reason     string
	Occurrence string
}

// OverlaySender is the minimal slice of playerlink.Client needed by Painter.
type OverlaySender interface {
	SetOverlay(ctx context.Context, owner, state string, fields map[string]any) error
}

// SnapshotWatcher is the minimal slice of playerlink.Client needed by Watch.
type SnapshotWatcher interface {
	Watch(ctx context.Context, onSnapshot func(playerlink.SnapshotDelivery)) error
}

type painter struct {
	player OverlaySender
	logger *zap.Logger
}

// NewPainter returns an overlay.Painter for "workfiles:" overlays.
func NewPainter(player OverlaySender, logger *zap.Logger) overlay.Painter {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &painter{player: player, logger: logger}
}

func (p *painter) Show(ctx context.Context, o overlay.Overlay) error {
	if p.player == nil {
		return nil
	}
	payload, ok := o.Payload.(OverlayPayload)
	if !ok {
		return fmt.Errorf("workfiles: unexpected overlay payload %T", o.Payload)
	}
	fields := map[string]any{}
	if payload.Title != "" {
		fields["title"] = payload.Title
	}
	if payload.Occurrence != "" {
		fields["occurrence"] = payload.Occurrence
	}
	var state string
	switch o.Kind {
	case KindQR:
		state = "qr"
		fields["url"] = payload.URL
	case KindUnavailable:
		state = "unavailable"
		if payload.Reason != "" {
			fields["reason"] = payload.Reason
		}
	default:
		return fmt.Errorf("workfiles: unknown overlay kind %q", o.Kind)
	}
	if err := p.player.SetOverlay(ctx, playerOverlayOwner, state, fields); err != nil {
		p.logger.Warn("Failed to show work files overlay", zap.String("state", state), zap.Error(err))
		return err
	}
	return nil
}

func (p *painter) Hide(ctx context.Context, _ overlay.Overlay) error {
	if p.player == nil {
		return nil
	}
	if err := p.player.SetOverlay(ctx, playerOverlayOwner, "hidden", nil); err != nil {
		p.logger.Warn("Failed to hide work files overlay", zap.Error(err))
		return err
	}
	return nil
}

// Coordinator bridges feral-display's workFiles snapshot requests to the
// overlay controller and capability token store.
type Coordinator struct {
	overlays *overlay.Controller
	store    *Store
	lanAddr  func() string
	hubPort  int
	logger   *zap.Logger

	mu             sync.Mutex
	lastOccurrence string
	lastSeq        uint64
	activeToken    string
}

// NewCoordinator constructs a Coordinator for Watch or direct unit tests.
func NewCoordinator(
	overlays *overlay.Controller,
	store *Store,
	lanAddr func() string,
	hubPort int,
	logger *zap.Logger,
) *Coordinator {
	if lanAddr == nil {
		lanAddr = LANAddress
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Coordinator{
		overlays: overlays,
		store:    store,
		lanAddr:  lanAddr,
		hubPort:  hubPort,
		logger:   logger,
	}
}

func (c *Coordinator) releaseActiveToken() {
	c.mu.Lock()
	tok := c.activeToken
	c.activeToken = ""
	c.mu.Unlock()
	if tok != "" && c.store != nil {
		c.store.Release(tok)
	}
}

// OnOverride satisfies overlay.Listener when a higher-priority overlay (such as
// setup or browser pairing) replaces the work-files QR.
func (c *Coordinator) OnOverride(_ overlay.Overlay) {
	c.releaseActiveToken()
}

// OnClose satisfies overlay.Listener.
func (c *Coordinator) OnClose() {
	c.releaseActiveToken()
}

// HandleSnapshot reconciles one feral-display snapshot delivery.
func (c *Coordinator) HandleSnapshot(ctx context.Context, snap playerlink.Snapshot, initial bool) {
	wf := snap.WorkFiles
	if wf == nil || !wf.Visible {
		c.mu.Lock()
		if wf != nil {
			c.lastOccurrence = wf.Occurrence
			c.lastSeq = wf.Seq
		} else {
			c.lastOccurrence = ""
			c.lastSeq = 0
		}
		tok := c.activeToken
		c.activeToken = ""
		c.mu.Unlock()
		if tok != "" && c.store != nil {
			c.store.Release(tok)
		}
		if c.overlays != nil {
			_ = c.overlays.HideOwned(c)
		}
		return
	}

	c.mu.Lock()
	sameRequest := wf.Occurrence == c.lastOccurrence && wf.Seq == c.lastSeq
	if sameRequest {
		c.mu.Unlock()
		if initial && c.overlays != nil && (snap.Overlay == nil || snap.Overlay.Owner != playerOverlayOwner) {
			if c.overlays.Replay(c) {
				return
			}
			// Fall through to re-mint/show if our overlay was no longer current.
		} else {
			return
		}
	} else {
		c.lastOccurrence = wf.Occurrence
		c.lastSeq = wf.Seq
		c.mu.Unlock()
	}

	var o overlay.Overlay
	var newToken string
	ip := strings.TrimSpace(c.lanAddr())
	if ip == "" {
		o = overlay.Overlay{
			Kind: KindUnavailable,
			Payload: OverlayPayload{
				Title:      wf.Title,
				Reason:     "Connect this Art Computer to Wi-Fi to transfer saved files.",
				Occurrence: wf.Occurrence,
			},
		}
	} else {
		token, err := c.store.Mint(wf.WorkKey, wf.Title)
		if err != nil {
			c.logger.Warn("Cannot mint work files token", zap.Error(err))
			return
		}
		newToken = token
		hostPort := net.JoinHostPort(ip, strconv.Itoa(c.hubPort))
		o = overlay.Overlay{
			Kind: KindQR,
			Payload: OverlayPayload{
				URL:        "http://" + hostPort + "/files/" + token + "/",
				Title:      wf.Title,
				Occurrence: wf.Occurrence,
			},
		}
	}

	if c.overlays == nil {
		if newToken != "" && c.store != nil {
			c.store.Release(newToken)
		}
		return
	}
	_, _, err := c.overlays.Show(ctx, c, o, overlay.Automatic)
	if err != nil {
		if newToken != "" && c.store != nil {
			c.store.Release(newToken)
		}
		if errors.Is(err, overlay.ErrRejected) {
			c.logger.Info("Work files QR deferred: another overlay owns the screen")
		} else {
			c.logger.Warn("Failed to queue work files overlay", zap.Error(err))
		}
		return
	}
	c.mu.Lock()
	prev := c.activeToken
	c.activeToken = newToken
	c.mu.Unlock()
	if prev != "" && prev != newToken && c.store != nil {
		c.store.Release(prev)
	}
}

// Watch subscribes to feral-display snapshots and drives c until ctx cancels.
func Watch(ctx context.Context, player SnapshotWatcher, c *Coordinator, logger *zap.Logger) {
	if player == nil || c == nil {
		return
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := player.Watch(ctx, func(delivery playerlink.SnapshotDelivery) {
			c.HandleSnapshot(ctx, delivery.Snapshot, delivery.Initial)
		})
		if ctx.Err() != nil {
			return
		}
		logger.Info("Work files watcher disconnected", zap.Error(err))
		if time.Since(started) >= time.Minute {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, 30*time.Second)
	}
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// LANAddress returns this device's active local IPv4 address for LAN clients,
// preferring the default-route interface and falling back to an active LAN
// interface so isolated museum Wi-Fi networks without a default gateway work.
func LANAddress() string {
	if ip := defaultRouteIPv4(); ip != "" {
		return ip
	}
	return interfaceLANIPv4()
}

func defaultRouteIPv4() string {
	conn, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer func() { _ = conn.Close() }()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP == nil {
		return ""
	}
	ip, ok := netip.AddrFromSlice(addr.IP)
	if !ok {
		return ""
	}
	ip = ip.Unmap()
	if !ip.Is4() || ip.IsLoopback() || ip.IsUnspecified() || cgnatPrefix.Contains(ip) {
		return ""
	}
	return ip.String()
}

func interfaceLANIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var fallback string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") ||
			strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "virbr") ||
			strings.HasPrefix(name, "tailscale") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			if !ip.Is4() || ip.IsLoopback() || ip.IsUnspecified() || cgnatPrefix.Contains(ip) {
				continue
			}
			if ip.IsPrivate() && (strings.HasPrefix(name, "wl") || strings.HasPrefix(name, "en") || strings.HasPrefix(name, "eth")) {
				return ip.String()
			}
			if fallback == "" && (ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
				fallback = ip.String()
			}
		}
	}
	return fallback
}
