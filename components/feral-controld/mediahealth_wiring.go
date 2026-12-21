package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/config"
	constants "github.com/feral-file/ffos-user/components/feral-controld/constant"
	"github.com/feral-file/ffos-user/components/feral-controld/ff1config"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/screenshot"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/uarewrite"
)

// mediaHealthMinFreeBytes is the free-space reserve below which the media
// observation store refuses writes: the offline cache's own default reserve
// (which keeps the larger of 5 GiB or 10% free), so the two never fight over
// the last gigabytes. The store never evicts, so this guard is the only thing
// that keeps it from being the writer that fills the disk.
const mediaHealthMinFreeBytes = offlinecache.DefaultMinFreeDiskBytes

// wireMediaHealth builds the media observation service
// (feral-file/ffos-user#392): the bbolt store, the L0 probe over the offline
// cache's guarded fetcher, the accept-time pass, and the during-play
// lookahead. nil when disabled or when the store cannot be opened — the daemon
// then runs exactly as before #392: display requests forwarded
// unprobed, nothing skipped, no per-item status.
//
// rewriter is the kiosk's gateway policy, so the probe sees the same wire
// the player fetches (ipfs.io/dweb.link content-addressed paths go to the
// replacement gateway; other paths on those hosts get the policy agent).
// A nil *uarewrite.Policy must NOT be assigned to the interface field — a
// typed nil would pass the nil check inside the probe — hence the guard.
//
// online is the device's applied internet verdict (the mediator's
// connectivity edges, see main): play failures observed while it is false
// are recorded but never counted, so an outage cannot mark the wall broken.
//
// overrideActive says the kiosk interceptor runs and will load a work
// through the fallback gateway the probe found serving it.
func wireMediaHealth(cfg config.MediaHealthConfig, rewriter *uarewrite.Policy, overrideActive bool, kioskUA func() string, online func() bool, replayable func(string) bool, localSource func(string) (string, bool), logger *zap.Logger) (*mediahealth.Service, *mediahealth.Lookahead) {
	gateways := mediahealth.NewGateways(cfg.IPFSGateways, cfg.ArweaveGateways)
	if cfg.Disabled {
		logger.Warn("media health disabled by config; display requests are forwarded unprobed and nothing is skipped")
		return nil, nil
	}
	store, err := mediahealth.Open(constants.MEDIA_HEALTH_STORE_FILE, mediahealth.Options{
		Build:            mediahealth.Build{Controld: installedControldVersion()},
		Gateways:         gateways,
		MinFreeBytes:     mediaHealthMinFreeBytes,
		RenderConclusive: cfg.RenderConclusive,
		Logger:           logger,
	})
	if errors.Is(err, mediahealth.ErrStoreCheckRunaway) {
		// The only fatal store error, and early in startup on purpose: the
		// damaged file is already deleted, but the integrity check's
		// goroutine on it cannot be stopped and keeps allocating. Exiting
		// is the only way to stop it; Restart=always brings controld back
		// in 5 s with a fresh store, so the cost is one restart, never a
		// loop (see mediahealth.Open).
		logger.Fatal("media health store check ran away on a damaged store; restarting with a fresh store", zap.Error(err))
	}
	if err != nil {
		// Not fatal: this daemon owns every recovery surface on the device,
		// and a store that will not open must cost observations, never the
		// wall. Restart=always retries on the next start.
		logger.Error("media health store unavailable; running without media observations", zap.Error(err))
		return nil, nil
	}
	maxBytes := cfg.ProbeMaxBytes
	if maxBytes <= 0 {
		maxBytes = mediahealth.DefaultProbeMaxBytes
	}
	probe := &mediahealth.Probe{
		Fetcher:        offlinecache.NewMediaHealthFetcher(net.DefaultResolver),
		Validator:      mediahealth.NewContentValidator(maxBytes, cfg.KnownBadPageMarkers),
		MaxBytes:       maxBytes,
		Gateways:       gateways,
		OverrideActive: overrideActive,
		KioskUserAgent: kioskUA,
	}
	if rewriter != nil {
		probe.Rewriter = rewriter
	}
	// One HostLimiter for the pass and the lookahead: per-host pacing and
	// 429/503 cooldowns only work if both consumers see the same state.
	prober := &mediahealth.Prober{
		Probe:       probe,
		Store:       store,
		Logger:      logger,
		Hosts:       &mediahealth.HostLimiter{},
		Online:      online,
		Items:       cfg.CastItems,
		Concurrency: cfg.CastConcurrency,
	}
	var lookahead *mediahealth.Lookahead
	if cfg.Lookahead >= 0 {
		lookahead = &mediahealth.Lookahead{Prober: prober, Store: store, Logger: logger}
	}
	svc := mediahealth.New(mediahealth.Config{
		Store:       store,
		Prober:      prober,
		Lookahead:   lookahead,
		Online:      online,
		Replayable:  replayable,
		LocalSource: localSource,
		Logger:      logger,
	})
	count, _ := store.Count()
	logger.Info("media health store opened",
		zap.String("path", constants.MEDIA_HEALTH_STORE_FILE),
		zap.Int("records", count),
		zap.Int("probe_max_bytes", maxBytes),
		zap.Int("cast_items", cmp.Or(cfg.CastItems, mediahealth.DefaultPassItems)),
		zap.Int("cast_concurrency", cmp.Or(cfg.CastConcurrency, mediahealth.DefaultConcurrency)),
		zap.Bool("lookahead", lookahead != nil),
		zap.Bool("rewriter", rewriter != nil))
	return svc, lookahead
}

// installedControldVersion reads the installed version from the FF1 config
// file (the same source device status reports as installedVersion). Best
// effort: "" when unreadable — the build stamp on a record is diagnostic,
// never a gate.
func installedControldVersion() string {
	build, err := ff1config.ReadInstalled()
	if err != nil {
		return ""
	}
	return build.Version
}

// mediaHealthCursorReconciler flags the play cursor on every player session.
// A session can be a restarted player (numbering starts over) or a reconnect
// to the same one, so the service decides from the list itself which it was
// (see mediahealth.Drainer).
func mediaHealthCursorReconciler(svc *mediahealth.Service) func(context.Context) {
	return func(context.Context) { svc.ResetOutcomeCursor() }
}

// wireMediaHealthL1 builds the nightly render runner (mediahealth/l1.go)
// when mediaHealth.l1.enabled is set and the offline cache's renderer
// exists; nil otherwise, with one log line saying why, so a device whose
// operator expected L1 can see from the journal that it is off.
func wireMediaHealthL1(cfg config.MediaHealthConfig, store *mediahealth.Store, renderer mediahealth.Renderer, asleepSince func() (time.Time, bool), admit func() bool, logger *zap.Logger) *mediahealth.L1 {
	if cfg.L1 == nil || !cfg.L1.Enabled {
		logger.Info("media health: L1 render probe off (mediaHealth.l1.enabled is not set)")
		return nil
	}
	if renderer == nil {
		logger.Warn("media health: L1 render probe enabled but no headless renderer (offline cache disabled); not running")
		return nil
	}
	known := knownBadFingerprints(cfg, logger)
	l1cfg := mediahealth.L1Config{
		Store:                  store,
		Renderer:               renderer,
		AsleepSince:            asleepSince,
		Admit:                  admit,
		Logger:                 logger,
		MaxPerNight:            cfg.L1.MaxPerNight,
		MinAsleep:              time.Duration(cfg.L1.MinAsleepSeconds) * time.Second,
		BlankVarianceThreshold: cfg.L1.BlankVarianceThreshold,
		KnownBad:               known,
		Settle:                 time.Duration(cfg.L1.SettleMs) * time.Millisecond,
		ConfirmSettle:          time.Duration(cfg.L1.ConfirmSettleMs) * time.Millisecond,
	}
	l1 := mediahealth.NewL1(l1cfg)
	logger.Info("media health: L1 render probe on",
		zap.Int("max_per_night", cfg.L1.MaxPerNight),
		zap.Int("min_asleep_seconds", cfg.L1.MinAsleepSeconds),
		zap.Int("known_bad_fingerprints", len(known)),
		zap.Bool("admission_gate", admit != nil))
	return l1
}

// knownBadFingerprints parses the l1 block's fingerprints, dropping (and
// logging) any that do not parse. Shared by the nightly render and the wall
// capture so both classify alike.
func knownBadFingerprints(cfg config.MediaHealthConfig, logger *zap.Logger) []mediahealth.Fingerprint {
	if cfg.L1 == nil {
		return nil
	}
	var known []mediahealth.Fingerprint
	for _, fp := range cfg.L1.KnownBad {
		parsed, err := mediahealth.ParseFingerprint(fp.PHash, fp.MaxDistance, fp.Label)
		if err != nil {
			logger.Warn("media health: dropping unparsable known-bad fingerprint", zap.Error(err))
			continue
		}
		known = append(known, parsed)
	}
	return known
}

// defaultWallMaxEdge is the wall capture's longer edge: the nightly
// render's viewport, so the two classify comparable frames.
const defaultWallMaxEdge = 1024

// wireWallCapture builds the wall-capture runner when
// mediaHealth.wallCapture.enabled is set; nil otherwise, with one log line.
func wireWallCapture(cfg config.MediaHealthConfig, svc *mediahealth.Service, kiosk screenshot.ArtworkCapturer, asleep func() bool, logger *zap.Logger) *mediahealth.WallCapture {
	if cfg.WallCapture == nil || !cfg.WallCapture.Enabled {
		logger.Info("media health: wall capture off (mediaHealth.wallCapture.enabled is not set)")
		return nil
	}
	if svc == nil || kiosk == nil {
		return nil
	}
	maxEdge := cfg.WallCapture.MaxEdge
	if maxEdge <= 0 || maxEdge > screenshot.MaxDimension {
		maxEdge = defaultWallMaxEdge
	}
	var threshold float64
	if cfg.L1 != nil {
		threshold = cfg.L1.BlankVarianceThreshold
	}
	known := knownBadFingerprints(cfg, logger)
	settle := time.Duration(cfg.WallCapture.SettleMs) * time.Millisecond
	if settle <= 0 {
		settle = mediahealth.DefaultWallSettle
	}
	w := mediahealth.NewWallCapture(mediahealth.WallCaptureConfig{
		Store:                  svc.Store(),
		Capturer:               kioskWall{kiosk: kiosk, maxEdge: maxEdge},
		Deliver:                svc.ObserveWallFrame,
		Awake:                  func() bool { return asleep == nil || !asleep() },
		Settle:                 settle,
		KnownBad:               known,
		BlankVarianceThreshold: threshold,
		Logger:                 logger,
	})
	logger.Info("media health: wall capture on",
		zap.Duration("settle", settle), zap.Int("max_edge", maxEdge),
		zap.Int("known_bad_fingerprints", len(known)))
	return w
}

// kioskWall adapts the screenshot package's artwork capture to the media
// health runner. A busy capturer (the hub's screenshot is running), a
// covered artwork and an unreachable kiosk are not evidence.
type kioskWall struct {
	kiosk   screenshot.ArtworkCapturer
	maxEdge int
}

func (k kioskWall) CaptureWall(ctx context.Context) (*mediahealth.WallFrame, error) {
	frame, err := k.kiosk.CaptureArtwork(ctx, k.maxEdge)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", mediahealth.ErrFrameUnavailable, err)
	}
	return &mediahealth.WallFrame{Image: frame.Image, Masks: frame.Masks, Clipped: frame.Clipped, Occurrence: frame.Occurrence}, nil
}

// playerLayout adapts the player's presentation.layout to the screenshot
// package, which does not depend on playerlink.
type playerLayout struct{ player *playerlink.Client }

func (p playerLayout) PresentationLayout(ctx context.Context) (screenshot.Layout, error) {
	l, err := p.player.PresentationLayout(ctx)
	if err != nil {
		return screenshot.Layout{}, err
	}
	rect := func(r playerlink.LayoutRect) screenshot.Rect {
		return screenshot.Rect{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}
	}
	out := screenshot.Layout{Revision: l.Revision, Age: time.Duration(l.AgeMS) * time.Millisecond,
		Width: l.Width, Height: l.Height, Clean: l.Clean}
	if l.Occurrence != nil {
		out.Occurrence = *l.Occurrence
	}
	if l.Artwork != nil {
		art := rect(*l.Artwork)
		out.Artwork = &art
	}
	for _, m := range l.Masks {
		out.Masks = append(out.Masks, rect(m))
	}
	return out, nil
}

// observeMediaHealth feeds svc each polled status.
func observeMediaHealth(svc *mediahealth.Service) func(*status.PlayerStatus) {
	return func(st *status.PlayerStatus) {
		presented := ""
		if st != nil && st.Runtime != nil && st.Runtime.Presented != nil {
			presented = st.Runtime.Presented.ID
		}
		svc.ObservePresented(presented)
		if st == nil || (st.Command != string(commands.CMD_DISPLAY_PLAYLIST) && st.Command != string(commands.CMD_DISPLAY_DEFAULT_PLAYLIST)) || st.Items == nil || st.Index == nil {
			svc.ObservePlayback(nil, 0, nil, nil)
			return
		}
		svc.ObservePlayback(*st.Items, *st.Index, st.RenderStatus, st.Outcomes)
	}
}
