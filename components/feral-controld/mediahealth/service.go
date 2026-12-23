package mediahealth

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// Service is the one object main.go wires: the store, the prober and the
// lookahead behind the three seams the rest of the daemon uses.
//
//   - commandrouter: Preflight (admission + record) — through its own
//     consumer-owned interface.
//   - playercontrol: BrokenSources, the set the player skips.
//   - status: ObservePlayback (outcome drain + lookahead feed) and
//     ItemHealths (the player_status annotation); Report for getMediaHealth.
//   - devicectl: Reset (factory reset).
type Service struct {
	store      *Store
	prober     *Prober
	lookahead  *Lookahead
	drainer    Drainer
	logger     *zap.Logger
	now        func() time.Time
	online     func() bool
	replayable func(source string) bool
	// localSource is Config.LocalSource; nil when nothing is read by address.
	localSource func(source string) (string, bool)
	// wallCapture judges the wall's own frame (wall_capture.go); nil when
	// off. Set once at wiring, before the poller starts (SetWallCapture).
	wallCapture *WallCapture
	// mu guards drainer: ObservePlayback runs on the status poller goroutine
	// and ResetOutcomeCursor on the player reconciler's.
	mu sync.Mutex
}

// Config builds a Service.
type Config struct {
	Store  *Store
	Prober *Prober
	// Lookahead may be nil (no during-play probing).
	Lookahead *Lookahead
	// Online reports the device's current internet verdict (the mediator's
	// applied connectivity state). Play failures observed while it is false
	// are recorded but never counted toward a verdict. nil means "unknown",
	// which is treated as OFFLINE: until the daemon has a verdict, a
	// failure cannot be blamed on the source.
	Online func() bool
	// Replayable, when set, reports whether the offline cache can serve a
	// source from a confirmed capture. A replayable source is never skipped:
	// the player would pass over a work that replay interception could have
	// shown (the same reason the display request rescue exists).
	Replayable func(source string) bool
	// LocalSource, when set, names the source the device reads a work from
	// itself by content address. Such a work has no origin to judge, so it is
	// looked up, probed and recorded as held by the device (IsDeviceHeld).
	LocalSource func(source string) (string, bool)
	Logger      *zap.Logger
	Now         func() time.Time
}

// New wires a Service. The lookahead's Run must be driven by the caller.
func New(cfg Config) *Service {
	s := &Service{
		store:       cfg.Store,
		prober:      cfg.Prober,
		lookahead:   cfg.Lookahead,
		logger:      cfg.Logger,
		now:         cfg.Now,
		online:      cfg.Online,
		replayable:  cfg.Replayable,
		localSource: cfg.LocalSource,
	}
	if s.logger == nil {
		s.logger = zap.NewNop()
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// SetWallCapture attaches the wall-capture runner; call before the status
// poller starts.
func (s *Service) SetWallCapture(w *WallCapture) { s.wallCapture = w }

// ObserveWallFrame folds a classified capture of the wall into its source's
// record as a StageFrame outcome.
func (s *Service) ObserveWallFrame(o Outcome) { s.applyOutcome(o, s.isOnline()) }

func (s *Service) isOnline() bool { return s.online != nil && s.online() }

// GatewayOverride is the kiosk interceptor's per-request lookup: the same
// path on the fallback gateway the probe found serving this content, when
// there is one (Store.GatewayOverride).
func (s *Service) GatewayOverride(rawURL, referrer string) (string, bool) {
	return s.store.GatewayOverride(rawURL, referrer)
}

// Store exposes the store for the surfaces that read it directly.
func (s *Service) Store() *Store { return s.store }

// Preflight is the accept-time pass; see Prober.Preflight.
func (s *Service) Preflight(ctx context.Context, sources []string) []ProbeResult {
	held := make([]string, len(sources))
	for i, source := range sources {
		held[i] = s.heldSource(source)
	}
	return s.prober.Preflight(ctx, held)
}

// heldSource is the source a work is judged under (Config.LocalSource).
func (s *Service) heldSource(source string) string {
	if s.localSource != nil {
		if local, ok := s.localSource(source); ok {
			return local
		}
	}
	return source
}

// BrokenSources returns, sorted, every source the player must pass over: the
// conclusively broken ones, whatever playlist they are in, minus any the
// offline cache can replay — a dead ORIGIN is not a dead ITEM then. Nothing
// on a store error, which skips nothing.
func (s *Service) BrokenSources() []string {
	sources, err := s.store.Broken(s.now())
	if err != nil {
		s.logger.Warn("media health: broken sources unavailable", zap.Error(err))
		return nil
	}
	if s.replayable != nil {
		sources = slices.DeleteFunc(sources, s.replayable)
	}
	// A work the device reads by its address is never played from the URL a
	// verdict was kept under, so an old gateway verdict must not skip it.
	if s.localSource != nil {
		sources = slices.DeleteFunc(sources, func(source string) bool {
			_, local := s.localSource(source)
			return local
		})
	}
	return sources
}

// ResetOutcomeCursor tells the drainer a player session started. The player
// MAY have restarted (its numbering with it) or the session may be a
// reconnect to the same one; the next list settles which (Drainer).
func (s *Service) ResetOutcomeCursor() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drainer.Reset()
}

// ItemHealths annotates the player's item list; nil on error. skipped is the
// player's own report of the indices it passes over, nil from a player that
// cannot skip.
func (s *Service) ItemHealths(items []dp1playlist.PlaylistItem, skipped []int) []ItemHealth {
	sources := make([]string, len(items))
	for i := range items {
		sources[i] = s.heldSource(items[i].Source)
	}
	records, err := s.store.GetMany(sources)
	if err != nil {
		s.logger.Warn("media health: item health unavailable for this status round", zap.Error(err))
		return nil
	}
	skippedAt := skippedSet(skipped)
	now := s.now()
	out := make([]ItemHealth, len(sources))
	for i, src := range sources {
		if unsupportedSource(src) {
			out[i] = unsupportedHealth(skippedAt[i])
			continue
		}
		rec := records[src]
		h := itemHealthOf(rec)
		h.Skipped = skippedAt[i]
		if h.State == StateBroken && !h.Skipped {
			h.Unskipped = s.unskippedReason(src, rec, skipped != nil, now)
		}
		out[i] = h
	}
	return out
}

// unskippedReason says why a broken record is not being skipped by the
// player, in the order BrokenSources refuses it: the player cannot skip, the
// cache can replay it, the verdict expired, else it IS in the set now and
// the player does not hold that set yet — or plays the work anyway (on
// screen already, repeat-one, nothing else to play).
func (s *Service) unskippedReason(source string, rec *Record, canSkip bool, now time.Time) Unskipped {
	switch {
	case !canSkip:
		return UnskippedPlayer
	case s.replayable != nil && s.replayable(source):
		return UnskippedReplayable
	case rec == nil || !rec.Conclusive(now):
		return UnskippedExpired
	default:
		return UnskippedPending
	}
}

func skippedSet(skipped []int) map[int]bool {
	set := make(map[int]bool, len(skipped))
	for _, i := range skipped {
		if i >= 0 {
			set[i] = true
		}
	}
	return set
}

// Report builds the getMediaHealth rows for the items on screen.
func (s *Service) Report(items []dp1playlist.PlaylistItem, skipped []int) ([]ReportItem, error) {
	in := make([]ReportInput, len(items))
	for i := range items {
		in[i] = ReportInput{ID: items[i].ID, Title: items[i].Title, Source: s.heldSource(items[i].Source)}
	}
	rows, err := s.store.Report(in)
	if err != nil {
		return nil, err
	}
	// The same overlay as ItemHealths, so the two surfaces never disagree.
	health := s.ItemHealths(items, skipped)
	for i := range rows {
		if i < len(health) {
			rows[i].Skipped = health[i].Skipped
			rows[i].Unskipped = health[i].Unskipped
			if unsupportedSource(in[i].Source) {
				rows[i].State, rows[i].Category = health[i].State, health[i].Category
				rows[i].Reason, rows[i].Layer = health[i].Reason, health[i].Layer
				rows[i].Issue, rows[i].IssueSince, rows[i].NextCheckAt = "", "", ""
			}
		}
	}
	return rows, nil
}

// ObservePresented passes the player's presented occurrence to the wall
// capture; call it before ObservePlayback with the same poll.
func (s *Service) ObservePresented(occurrence string) {
	s.wallCapture.ObservePresented(occurrence)
}

// ObservePlayback is the status poller's hook: it drains the player's list of
// finished plays into the store and feeds the lookahead and the wall capture
// the current snapshot. items nil means no playlist is on screen; outcomes nil
// is a player that does not report its plays, which only L0 then judges.
func (s *Service) ObservePlayback(items []dp1playlist.PlaylistItem, index int, renderStatus *int, outcomes *Outcomes) {
	sources := make([]string, len(items))
	for i := range items {
		sources[i] = s.heldSource(items[i].Source)
	}
	if s.lookahead != nil {
		s.lookahead.Observe(sources, index)
	}
	if items != nil {
		s.wallCapture.Observe(sources, index, renderStatus)
	} else {
		s.wallCapture.Observe(nil, -1, nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fresh, gap, _ := s.drainer.Drain(outcomes)
	if gap > 0 {
		s.logger.Warn("media health: player outcome list wrapped between polls; outcomes were lost",
			zap.Int64("missed", gap))
	}
	online := s.isOnline()
	for _, o := range fresh {
		s.applyOutcome(o, online)
	}
}

// applyOutcome folds one finished play or wall frame into the store. The
// player reports a play once, when it presented or when its retries ran out,
// so every failure here is a play of its own.
func (s *Service) applyOutcome(o Outcome, online bool) {
	if contentpath.IsDeviceLocalSource(s.heldSource(o.Source)) {
		// A device-local work (onchfs, web3) plays only once the device has
		// resolved it from chain (offlinecache's materializers); until then
		// the player fails it for want of bytes, not because the work is
		// broken, and an RPC outage or a slow first read must never
		// conclude a verdict, which would skip it. Nothing heals one either:
		// L0 never probes a device-held source. So nothing is recorded.
		return
	}
	if _, err := s.store.ApplyOutcome(o, online); err != nil && !errors.Is(err, ErrLowDisk) {
		s.logger.Warn("media health: recording play outcome failed", zap.String("stage", o.Stage), zap.Error(err))
	}
}

// Reset closes the store and removes its directory (factory reset). The
// Service is unusable afterwards; the daemon reboots in that path.
func (s *Service) Reset() error {
	if err := s.store.Close(); err != nil {
		s.logger.Warn("media health: closing store before reset", zap.Error(err))
	}
	return Destroy(s.store.Path())
}

// Close releases the store.
func (s *Service) Close() error {
	return s.store.Close()
}
