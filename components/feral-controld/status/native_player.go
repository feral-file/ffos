package status

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// PlayerStatusSource keeps the external controller DTO at controld's boundary.
// The native protocol speaks playback state, never controller command envelopes.
type PlayerStatusSource interface {
	FetchPlayerStatus(context.Context) (*PlayerStatus, error)
}

// NativeSnapshotSource supplies host state with its playlist documents filled
// in (playerlink.Client).
type NativeSnapshotSource interface {
	SnapshotWithPlaylists(context.Context) (playerlink.Snapshot, error)
}

type NativePlayer struct {
	Source NativeSnapshotSource

	// decoded memoizes the last playlist document decoded for a status, by
	// the digest the player named it with (protocol version 2,
	// feral-file/feral-file#3597). A digest names exact bytes, so the entry
	// is valid for as long as that digest is the one being reported.
	//
	// Why: this runs on every poll (5 s) and after every command, and
	// decoding a 1 MiB document measured 67 ms and 20 MB of allocations per
	// call. One entry is enough: a status is built from exactly one document,
	// and it changes only when the cast does.
	mu            sync.Mutex
	decodedDigest string
	decoded       *dp1.Playlist
}

// RuntimeStatus is additive to the established controller status contract.
// It preserves admission/loading/failure information even while an outgoing
// occurrence remains visible. No artist-supplied health or trust fields enter it.
type RuntimeStatus struct {
	WaitingForSource    bool                            `json:"-"`
	PresentedOwnsCast   *bool                           `json:"-"` // Internal refresh ownership from the native host.
	Notice              *playerlink.RuntimeNotice       `json:"notice,omitempty"`
	Media               json.RawMessage                 `json:"media,omitempty"`
	Engine              json.RawMessage                 `json:"engine,omitempty"`
	Instance            string                          `json:"instance"`
	Generation          uint64                          `json:"generation"`
	Host                string                          `json:"host"`
	Renderer            string                          `json:"renderer"`
	Stopped             bool                            `json:"stopped"`
	Sleeping            bool                            `json:"sleeping"`
	Storage             playerlink.StorageStatus        `json:"storage"`
	Recovery            *playerlink.RecoveryStatus      `json:"recovery,omitempty"`
	PresentationFailure *playerlink.PresentationFailure `json:"presentationFailure,omitempty"`
	Selected            *OccurrenceStatus               `json:"selected"`
	Presented           *OccurrenceStatus               `json:"presented"`
	ScheduleOutcome     *playerlink.ScheduleOutcome     `json:"scheduleOutcome,omitempty"`
	PendingUpdate       *playerlink.PendingUpdate       `json:"pendingUpdate,omitempty"`
	UpdateOutcome       *playerlink.UpdateOutcome       `json:"updateOutcome,omitempty"`
	MetadataError       string                          `json:"metadataError,omitempty"`
}

type OccurrenceStatus struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Index      int    `json:"index"`
	Stage      string `json:"stage"`
	Error      string `json:"error,omitempty"`
}

func occurrenceStatus(o *playerlink.Occurrence) *OccurrenceStatus {
	if o == nil {
		return nil
	}
	return &OccurrenceStatus{ID: o.ID, Generation: o.Generation, Index: o.Index, Stage: o.Stage, Error: o.Error}
}

func (p *NativePlayer) FetchPlayerStatus(ctx context.Context) (*PlayerStatus, error) {
	s, err := p.Source.SnapshotWithPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	return nativePlayerStatus(s, p.decodePlaylist)
}

func decodePlaylist(document json.RawMessage) (*dp1.Playlist, error) {
	playlist := &dp1.Playlist{}
	plan, err := playlist.DecodeWithPlan(document)
	if err != nil {
		return nil, err
	}
	if len(plan) > 0 {
		playlist.Original = playerlink.PlanOriginal(plan)
	}
	return playlist, nil
}

// decodePlaylist returns the decoded document, from the memo when ref names
// the document already decoded. Without a reference it decodes every time.
//
// Each caller gets its own Playlist value and its own Items slice, so one
// that replaces, appends to, reorders or re-slices the items cannot change
// what the next caller sees. What an item points to (display, provenance,
// note, raw JSON members) is still shared with the memo: every consumer
// today treats a status as read-only, and one that needs to edit an item in
// place must copy that item first.
func (p *NativePlayer) decodePlaylist(document json.RawMessage, ref *playerlink.PlaylistRef) (*dp1.Playlist, error) {
	if ref == nil || ref.Digest == "" {
		return decodePlaylist(document)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.decoded == nil || p.decodedDigest != ref.Digest {
		playlist, err := decodePlaylist(document)
		if err != nil {
			return nil, err
		}
		p.decoded, p.decodedDigest = playlist, ref.Digest
	}
	shared := *p.decoded
	shared.Items = slices.Clone(p.decoded.Items)
	return &shared, nil
}

// playPositions maps document indices to their positions in order, ascending.
func playPositions(indices, order []int) []int {
	if len(indices) == 0 {
		return indices
	}
	positions := make([]int, 0, len(indices))
	for position, index := range order {
		// The player lists them in ascending order.
		if _, listed := slices.BinarySearch(indices, index); listed {
			positions = append(positions, position)
		}
	}
	return positions
}

// NativePlayerStatus preserves existing numeric render codes, but code 2 now
// requires a host-composed frame. It is not proof of artwork visual correctness.
func NativePlayerStatus(s playerlink.Snapshot) (*PlayerStatus, error) {
	return nativePlayerStatus(s, func(document json.RawMessage, _ *playerlink.PlaylistRef) (*dp1.Playlist, error) {
		return decodePlaylist(document)
	})
}

func nativePlayerStatus(s playerlink.Snapshot, decode func(json.RawMessage, *playerlink.PlaylistRef) (*dp1.Playlist, error)) (*PlayerStatus, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	loop := LoopMode(s.Loop)
	// isPaused means "asleep" on the controller contract, and nothing else: the
	// web player set it only on its sleep screen, and a phone without a
	// sleepMode field reads it as "Sleeping" and stops polling metrics. A
	// stopped device or a video held before autoplay must not look asleep;
	// those states are reported in runtime (stopped, media).
	paused := s.Sleeping
	out := &PlayerStatus{Ok: true, IsPaused: &paused, LoopMode: &loop, Shuffle: &s.Shuffle,
		Runtime: &RuntimeStatus{PresentedOwnsCast: s.PresentedOwnsCast, Notice: s.Notice, Media: s.Media, Engine: s.Engine, Instance: s.Instance, Generation: s.Generation, Host: s.Host, Renderer: s.Renderer, Stopped: s.Stopped, Sleeping: s.Sleeping, Storage: s.Storage,
			Selected: occurrenceStatus(s.Selected), Presented: occurrenceStatus(s.Presented), ScheduleOutcome: s.ScheduleOutcome, PendingUpdate: s.PendingUpdate, UpdateOutcome: s.UpdateOutcome, Recovery: s.Recovery, PresentationFailure: s.PresentationFailure},
		DeviceSettings: &PlayerDeviceSettings{Framing: &s.Settings.Framing, Tombstone: &s.Settings.Tombstone, DefaultDuration: s.Settings.DurationSeconds}}
	// Global intent remains readable when stopped/asleep, but it must not create
	// a showing key or manufacture successful rendering after restart.
	// reference follows document: it names the same playlist, for the decode memo.
	out.Outcomes = playOutcomes(s)
	document, reference, playlistURL, occurrence := s.Playlist, s.PlaylistRef, s.PlaylistURL, s.Selected
	out.ContentContext = s.Context
	if s.Selected == nil && s.Presented == nil && s.WaitingSource != nil {
		document, reference, playlistURL = s.WaitingSource.Playlist, s.WaitingSource.PlaylistRef, s.WaitingSource.PlaylistURL
		out.ContentContext = s.WaitingSource.Context
		out.Runtime.WaitingForSource = true
	}
	if s.Presented != nil {
		document, reference, playlistURL, occurrence = s.PresentedPlaylist, s.PresentedPlaylistRef, s.PresentedPlaylistURL, s.Presented
		out.ContentContext = occurrence.Context
		out.DeviceSettings.ShowingKey = &occurrence.ID
		out.DeviceSettings.Margin = occurrence.Display.Margin
		out.DeviceSettings.Background = &occurrence.Display.Background
		out.DeviceSettings.Scaling = &occurrence.Display.Scaling
		if s.Composition != nil {
			out.DeviceSettings.CompositionRevision = &s.Composition.Revision
			out.DeviceSettings.Margin = s.Composition.Display.Margin
			out.DeviceSettings.Background = &s.Composition.Display.Background
			out.DeviceSettings.Scaling = &s.Composition.Display.Scaling
		}
	}
	var playPosition *int
	if len(document) > 0 && string(document) != "null" {
		playlist, err := decode(document, reference)
		if err != nil {
			// A schema mismatch must remain observable without turning a live
			// host into an apparent socket outage. Do not expose a partial typed
			// playlist that other consumers might mistake for valid source data.
			out.Playlist = nil
			out.Ok = false
			out.Runtime.MetadataError = "Native playlist metadata is incompatible with this controller"
			out.Error = &out.Runtime.MetadataError
		} else {
			out.Playlist = playlist
			out.Items = &out.Playlist.Items
			out.Command = "displayPlaylist"
			// `playlist` stays the document as admitted; `items` is what the
			// wall plays, in play order, and is what `index` counts in. They
			// differ only while shuffled (ff-player CanvasStatus). The order
			// belongs to the current cast, so an outgoing work from an older
			// cast keeps document order.
			currentCast := occurrence == nil || s.Presented == nil || (s.PresentedOwnsCast != nil && *s.PresentedOwnsCast)
			if s.SkippedIndices != nil {
				out.SkippedIndices = []int{}
				if currentCast {
					out.SkippedIndices = append(out.SkippedIndices, s.SkippedIndices...)
				}
			}
			if order := s.PlayOrder(len(playlist.Items)); order != nil && currentCast {
				played := slices.Clone(playlist.Items)
				for position, index := range order {
					played[position] = playlist.Items[index]
					if occurrence != nil && occurrence.Index == index {
						at := position
						playPosition = &at
					}
				}
				out.SkippedIndices = playPositions(out.SkippedIndices, order)
				out.Items = &played
			}
			// The selection counts in the same document only while the work
			// on screen belongs to the current cast.
			if sel := s.Selected; sel != nil && s.Presented != nil && currentCast && sel.ID != s.Presented.ID &&
				sel.Index >= 0 && sel.Index < len(playlist.Items) {
				at := sel.Index
				if order := s.PlayOrder(len(playlist.Items)); order != nil {
					at = slices.Index(order, sel.Index)
				}
				out.LoadingIndex = &at
			}
		}
	}
	if playlistURL != "" {
		out.PlaylistURL = &playlistURL
	}
	if occurrence != nil {
		out.Index = &occurrence.Index
		if playPosition != nil {
			out.Index = playPosition
		}
		render := 1
		switch occurrence.Stage {
		case "presented":
			render = 2
		case "failed":
			render = 3
			out.Error = &occurrence.Error
		}
		out.RenderStatus = &render
	}
	// Keep the retained artwork's identity, but report a terminal failure of
	// the requested artwork to controllers that only read the legacy status.
	if s.Selected != nil && s.Selected.Stage == "failed" && s.Recovery != nil && s.Recovery.Exhausted {
		failed := 3
		out.RenderStatus = &failed
		out.Error = &s.Selected.Error
	} else if s.Notice != nil {
		out.Error = &s.Notice.Message
	}
	return out, nil
}

// playOutcomes hands the player's finished plays to the media health store.
// nil stays nil: a player that reports none.
func playOutcomes(s playerlink.Snapshot) *mediahealth.Outcomes {
	if s.PlayOutcomes == nil {
		return nil
	}
	out := &mediahealth.Outcomes{CastSeq: int64(s.Generation), Entries: make([]mediahealth.Outcome, 0, len(s.PlayOutcomes))} //nolint:gosec // a selection counter
	for _, p := range s.PlayOutcomes {
		o := mediahealth.Outcome{Seq: p.Seq, Source: p.Source, Kind: mediahealth.OutcomeFail, Stage: p.Stage, Code: p.Code,
			At: time.UnixMilli(p.AtMs).UTC().Format(time.RFC3339Nano)}
		if p.OK {
			o.Kind, o.Stage, o.MediaType = mediahealth.OutcomeOK, mediahealth.StageReady, p.MediaType
		}
		out.Entries = append(out.Entries, o)
	}
	return out
}
