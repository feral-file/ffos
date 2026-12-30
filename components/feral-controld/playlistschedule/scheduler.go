// Package playlistschedule holds what controld still owns around a displayed
// playlist's schedule. The native host owns displayAt itself: it receives the
// whole document with activation times and selects each cohort on its own
// clock (playercontrol.Native). What remains here is:
//
//   - the player-push lock every playlist write takes, so a slow refresh
//     cannot overwrite a newer display request;
//   - the authority token refreshers re-check under that lock;
//   - the rejection of an unparseable displayAt before anything is sent;
//   - the refreshable source identity behind the displayed playlist, which
//     player status cannot carry (an inline series' unexpanded document and
//     an inline dynamic document's verdict).
package playlistschedule

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/display-protocol/dp1-go/displayat"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/sleepschedule"
)

// Scheduler serializes playlist writes to the player and retains the
// refreshable source of what was displayed.
type Scheduler interface {
	// Prepare returns the playlist unchanged, or nil when an item carries a
	// displayAt that does not parse, so the display request or refresh fails
	// before the player sees it. It advances AuthorityToken: a display
	// request or refresh that reaches here supersedes any refresh still
	// resolving. Call it under WithPlayerPush.
	Prepare(playlist *dp1.Playlist) *dp1.Playlist
	// WithPlayerPush runs fn under the player-push lock. Every playlist write
	// to the player (display request, refresh, content-policy sync) takes it,
	// so authority checks and the send they guard cannot interleave.
	WithPlayerPush(fn func())
	// SetInlineDynamicSource retains the last inline dynamic playlist a display request
	// accepted, WITH its signature verdict, or clears it with nil. Player
	// status serializes without the verdict (dp1.Playlist.Verification is
	// json:"-"), so without this a refresh would lose the original verdict in
	// its diagnostics (feral-file/ffos-user#307).
	SetInlineDynamicSource(playlist *dp1.Playlist)
	// InlineDynamicSource returns the retained verified inline dynamic
	// document (a clone, verdict intact), or nil. The refresher prefers it
	// over the player-status copy when the on-screen playlist id matches.
	InlineDynamicSource() *dp1.Playlist
	// SetRefreshSource retains the full refreshable source identity (URL,
	// inline dynamic, or inline static document) behind the playlist whose
	// dp1.Playlist.RefreshKey is playlistID. A recastForMode re-display reaches the player as a static
	// dp1_call with no playlistUrl/dynamicQuery of its own (see
	// recastForMode's doc), so without this the refresher would have no trace
	// of the original source (feralfile-bot F1 on PR #454, 2026-11-10 14:15).
	// A later display with a different id simply overwrites the one slot;
	// call with a zero Source to clear it. An inline document is persisted
	// (see Store): it is the one source nothing else can rebuild after a
	// restart.
	SetRefreshSource(playlistID string, source Source)
	// RefreshSource returns the source last retained by SetRefreshSource if
	// playlistID matches, else the zero Source. The id check keeps a
	// retained source from a since-superseded display request (a different playlist,
	// or default playback) from being reused for whatever is actually on
	// screen now.
	RefreshSource(playlistID string) Source
	// AuthorityToken changes whenever a display request or refresh reaches
	// Prepare. Refreshers snapshot it before slow URL/dynamic resolution and
	// re-check under WithPlayerPush so a stale refresh result cannot
	// overwrite a newer display request.
	AuthorityToken() uint64
}

// LocationFunc returns the device-local timezone used to resolve timezone-less
// displayAt values. Injected so tests can pin a zone without depending on
// /etc/localtime.
type LocationFunc func() *time.Location

type scheduler struct {
	// pushMu is the player-push lock (WithPlayerPush).
	pushMu sync.Mutex

	locFn  LocationFunc
	logger *zap.Logger
	store  Store

	mu sync.Mutex
	// authority advances on every Prepare (AuthorityToken).
	authority uint64
	// inlineDynamic is the retained verified inline dynamic source (see
	// SetInlineDynamicSource).
	inlineDynamic *dp1.Playlist
	// refreshSourceID/refreshSource: see SetRefreshSource's doc.
	refreshSourceID string
	refreshSource   Source
}

// New builds a scheduler without persistence. locFn may be nil;
// LocalTimezone is used in that case.
func New(locFn LocationFunc, logger *zap.Logger) Scheduler {
	return NewWithStore(locFn, nil, logger)
}

// NewWithStore builds a scheduler that restores the inline refresh source
// SetRefreshSource persisted, so an inline scheduled series cast still
// expands its later days after a controld restart.
func NewWithStore(locFn LocationFunc, store Store, logger *zap.Logger) Scheduler {
	if locFn == nil {
		locFn = sleepschedule.LocalTimezone
	}
	s := &scheduler{
		locFn:  locFn,
		logger: logger,
		store:  store,
	}
	s.restoreStaticRefreshSource()
	return s
}

func (s *scheduler) Prepare(playlist *dp1.Playlist) *dp1.Playlist {
	if playlist == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authority++
	for _, item := range playlist.Items {
		if item.DisplayAt != nil && !displayat.Parse(*item.DisplayAt, s.locFn()).IsValid() {
			// Do not let an invalid scheduling value quietly remove an item
			// from playback. playercontrol.Native refuses it too, but only at
			// the send, after the caller's pre-send work (verdict
			// invalidation, replay scope).
			s.logger.Warn("Rejecting playlist with invalid displayAt",
				zap.String("itemID", item.ID), zap.String("displayAt", *item.DisplayAt))
			return nil
		}
	}
	return playlist
}

func (s *scheduler) WithPlayerPush(fn func()) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	fn()
}

func (s *scheduler) AuthorityToken() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authority
}

func (s *scheduler) SetInlineDynamicSource(playlist *dp1.Playlist) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inlineDynamic = clonePlaylist(playlist)
}

func (s *scheduler) InlineDynamicSource() *dp1.Playlist {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clonePlaylist(s.inlineDynamic)
}

func (s *scheduler) SetRefreshSource(playlistID string, source Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshSourceID = playlistID
	s.refreshSource = snapshotSource(source)
	// The store holds the sources nothing else can rebuild after a restart:
	// an inline cast's unexpanded document, and an inline dynamic document
	// with items of its own, which player status reports only merged with the
	// query's results. A URL or pure dynamic cast is recovered from status.
	if s.store == nil {
		return
	}
	var err error
	if len(source.StaticDocument) > 0 || source.DynamicPlaylist.HasStaticBesideQuery() {
		err = s.store.Save(snapshotSource(source))
	} else {
		err = s.store.Clear()
	}
	if err != nil {
		s.logger.Warn("Failed to persist the inline schedule source", zap.Error(err))
	}
}

// restoreStaticRefreshSource reloads what SetRefreshSource persisted. A
// record without an inline document (written by a build that scheduled
// displayAt itself) is ignored.
func (s *scheduler) restoreStaticRefreshSource() {
	if s.store == nil {
		return
	}
	source, err := s.store.Load()
	if err != nil {
		s.logger.Warn("Failed to load the persisted inline schedule source", zap.Error(err))
		return
	}
	if source == nil {
		return
	}
	document := source.StaticDocument
	if len(document) == 0 {
		if !source.DynamicPlaylist.HasStaticBesideQuery() {
			return
		}
		if document, err = json.Marshal(source.DynamicPlaylist); err != nil {
			s.logger.Warn("Dropping the persisted inline schedule source", zap.Error(err))
			return
		}
	}
	// Written possibly by a build that did not check it; this device would
	// play it again.
	if err := dp1.CheckInlineCast(s.logger, "persisted inline schedule source", document); err != nil {
		s.logger.Warn("Dropping the persisted inline schedule source", zap.Error(err))
		return
	}
	var playlist dp1.Playlist
	if err := json.Unmarshal(document, &playlist); err != nil {
		s.logger.Warn("Dropping the persisted inline schedule source", zap.Error(err))
		return
	}
	s.refreshSourceID = playlist.RefreshKey()
	s.refreshSource = snapshotSource(*source)
}

func (s *scheduler) RefreshSource(playlistID string) Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	if playlistID == "" || s.refreshSourceID != playlistID {
		return Source{}
	}
	return snapshotSource(s.refreshSource)
}

func clonePlaylist(p *dp1.Playlist) *dp1.Playlist {
	if p == nil {
		return nil
	}
	out := *p
	if p.Items != nil {
		out.Items = append([]dp1playlist.PlaylistItem(nil), p.Items...)
	}
	if p.DynamicQueries != nil {
		out.DynamicQueries = append([]dp1.LegacyDynamicQuery(nil), p.DynamicQueries...)
	}
	return &out
}
