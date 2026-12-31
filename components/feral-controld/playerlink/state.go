package playerlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
)

// Snapshot is host state, not an artist document's self-report. Playlist and
// Item remain DP-1 documents: the transport must not discard extension fields.
// Selected describes intent; Presented describes the last composed occurrence.
type RuntimeNotice struct {
	Occurrence string `json:"occurrence"`
	Category   string `json:"category"`
	Message    string `json:"message"`
}

type WaitingSource struct {
	Playlist    json.RawMessage `json:"playlist"`
	PlaylistRef *PlaylistRef    `json:"playlistRef,omitempty"`
	PlaylistURL string          `json:"playlistUrl"`
	Context     string          `json:"context"`
}

// PlaylistRef names a playlist document the player holds, in place of the
// document itself. Digest is the lowercase hex SHA-256
// of the document's compact JSON, the bytes `playlist.get` returns.
type PlaylistRef struct {
	Digest    string `json:"digest"`
	ID        string `json:"id"`
	ItemCount int    `json:"itemCount"`
	Bytes     int    `json:"bytes"`
}

type ProtectionStatus struct {
	Thermal        bool `json:"thermal"`
	ServiceFailure bool `json:"serviceFailure"`
}

// PlayOutcome is one finished play: a work that presented, or one whose
// retries ran out (feral-display protocol/README.md, Broken sources).
type PlayOutcome struct {
	Seq       int64  `json:"seq"`
	AtMs      int64  `json:"atMs"`
	Source    string `json:"source"`
	OK        bool   `json:"ok"`
	MediaType string `json:"mediaType,omitempty"`
	Stage     string `json:"stage,omitempty"`
	Code      string `json:"code,omitempty"`
}

type Snapshot struct {
	// LiveObserved carries the network URLs a live online web artwork fetched,
	// published once after load settles so controld can cache it offline without
	// launching a second headless browser (feral-file#3635).
	LiveObserved *LiveObserved `json:"liveObserved,omitempty"`
	// WorkFiles carries the active work's request to show or hide its LAN
	// saved-files QR card (feral-file#3671).
	WorkFiles         *WorkFilesState `json:"workFiles,omitempty"`
	WaitingSource     *WaitingSource  `json:"waitingSource,omitempty"`
	PresentedOwnsCast *bool           `json:"presentedOwnsCast,omitempty"`
	Notice            *RuntimeNotice  `json:"notice,omitempty"`
	Engine            json.RawMessage `json:"engine,omitempty"`
	Instance          string          `json:"instance"`
	Generation        uint64          `json:"generation"`
	Revision          uint64          `json:"revision"`
	Host              string          `json:"host"`
	Renderer          string          `json:"renderer"`
	Selected          *Occurrence     `json:"selected"`
	Presented         *Occurrence     `json:"presented"`
	Composition       *Composition    `json:"composition"`
	// The player sends the *Ref fields and no documents. Client.Snapshot
	// returns them as sent; SnapshotWithPlaylists also fills the documents
	// from a cache. Watch deliveries are left as sent.
	Playlist             json.RawMessage `json:"playlist"`
	PlaylistRef          *PlaylistRef    `json:"playlistRef,omitempty"`
	PlaylistURL          string          `json:"playlistUrl"`
	PresentedPlaylist    json.RawMessage `json:"presentedPlaylist"`
	PresentedPlaylistRef *PlaylistRef    `json:"presentedPlaylistRef,omitempty"`
	PresentedPlaylistURL string          `json:"presentedPlaylistUrl"`
	// CohortPlaylistURL is the playlist URL of the timed cast the player
	// holds, started or not; "" for an inline one, nil when there is none.
	CohortPlaylistURL *string `json:"cohortPlaylistUrl,omitempty"`
	// CohortWaiting reports that the screen shows none of that cast's current
	// works and one can still get there.
	CohortWaiting bool   `json:"cohortWaiting,omitempty"`
	Context       string `json:"context"`
	Stopped       bool   `json:"stopped"`
	Sleeping      bool   `json:"sleeping"`
	Paused        bool   `json:"paused"`
	MediaPaused   bool   `json:"mediaPaused"`
	Loop          string `json:"loop"`
	Shuffle       bool   `json:"shuffle"`
	// Order lists the current playlist's document indices in play order. It
	// differs from document order only while shuffled.
	Order []int `json:"order,omitempty"`
	// PlayOutcomes is the player's bounded, in-memory list of how its recent
	// plays ended. nil on a player without brokenSources.v1. It carries source
	// URLs, so it goes to the media health store and to no controller.
	PlayOutcomes []PlayOutcome `json:"playOutcomes,omitempty"`
	// SkippedIndices lists the current playlist's document indices the player
	// passes over because their source is broken. nil: a player without
	// brokenSources.v1.
	SkippedIndices      []int                `json:"skippedIndices,omitempty"`
	Online              bool                 `json:"online"`
	ConnectivityKnown   bool                 `json:"connectivityKnown"`
	Protection          *ProtectionStatus    `json:"protection,omitempty"`
	Settings            Settings             `json:"settings"`
	ArtworkPermissions  ArtworkPermissions   `json:"artworkPermissions"`
	Overlay             *Overlay             `json:"overlay"`
	Media               json.RawMessage      `json:"media"`
	Storage             StorageStatus        `json:"storage"`
	Recovery            *RecoveryStatus      `json:"recovery,omitempty"`
	PresentationFailure *PresentationFailure `json:"presentationFailure,omitempty"`
	// Schedule is the pending one-shot cast, null when none. Only its presence
	// is read here; it carries a playlistRef instead of the document.
	Schedule        json.RawMessage  `json:"schedule"`
	ScheduleOutcome *ScheduleOutcome `json:"scheduleOutcome"`
	PendingUpdate   *PendingUpdate   `json:"pendingUpdate"`
	UpdateOutcome   *UpdateOutcome   `json:"updateOutcome"`
}

// HoldsPlayback reports whether the player holds any playback intent: a
// selected playlist with items that has not been stopped, a timed cast waiting for its first activation,
// or a pending scheduled cast. A conditional fallback must yield to all three;
// the host's own onlyIfNoPlaylist check sees only the first, and its replace
// would clear the other two.
func (s Snapshot) HoldsPlayback() bool {
	if s.WaitingSource != nil || (len(s.Schedule) > 0 && string(s.Schedule) != "null") {
		return true
	}
	// A stopped playlist (Disconnect) is kept by the host but holds nothing:
	// ff-player cleared the cast there, so the next boot fell back to the
	// default playlist instead of a black screen.
	if s.Stopped {
		return false
	}
	return s.PlaylistRef != nil && s.PlaylistRef.ItemCount > 0
}

// PlaysPlaylistURL reports whether what the player is on was cast from url.
func (s Snapshot) PlaysPlaylistURL(url string) bool {
	if s.WaitingSource != nil {
		return s.WaitingSource.PlaylistURL == url
	}
	return !s.Stopped && s.PlaylistRef != nil && s.PlaylistRef.ItemCount > 0 && s.PlaylistURL == url
}

// HasPendingCast reports a cast still to take the screen, which a replace would
// cancel: a scheduled one, or a timed one still waiting. CohortWaiting alone
// says whether a timed cast waits, whatever its source: the player keeps naming
// one that failed for good, in CohortPlaylistURL and WaitingSource alike.
func (s Snapshot) HasPendingCast() bool {
	if len(s.Schedule) > 0 && string(s.Schedule) != "null" {
		return true
	}
	return s.CohortWaiting
}

// HoldsCastOf reports whether url is on screen or still to come.
func (s Snapshot) HoldsCastOf(url string) bool {
	if s.PlaysPlaylistURL(url) || (s.CohortWaiting && s.CohortPlaylistURL != nil && *s.CohortPlaylistURL == url) {
		return true
	}
	var scheduled struct {
		PlaylistURL string `json:"playlistUrl"`
	}
	return json.Unmarshal(s.Schedule, &scheduled) == nil && scheduled.PlaylistURL == url
}

// ArtworkPermissions is the part of the player's global grants that controld
// reads. nil: a player without that grant.
type ArtworkPermissions struct {
	Gamepad *bool `json:"gamepad,omitempty"`
}

// PendingUpdate identifies a durable source refresh waiting for a slot boundary.
// Its item count describes the replacement, not the currently presented list.
type PendingUpdate struct {
	ID        string `json:"id"`
	ItemCount int    `json:"itemCount"`
}

type UpdateOutcome struct {
	ID             string `json:"id"`
	Outcome        string `json:"outcome"`
	ContentBlocked bool   `json:"contentBlocked"`
}

// PresentationFailure belongs to a retired outgoing occurrence. It must not
// be attributed to the replacement that is still loading.
type PresentationFailure struct {
	Occurrence string `json:"occurrence"`
	Generation uint64 `json:"generation"`
	Error      string `json:"error"`
}

// RecoveryStatus describes the host's bounded renderer retries. RetryDelayMS
// is the backoff chosen when the failure occurred, not a live countdown.
// The budget resets on explicit selection, or after 60 seconds presented.
type RecoveryStatus struct {
	Attempt          int    `json:"attempt"`
	Limit            int    `json:"limit"`
	Pending          bool   `json:"pending"`
	Exhausted        bool   `json:"exhausted"`
	LastError        string `json:"lastError"`
	FailedOccurrence string `json:"failedOccurrence"`
	RetryDelayMS     int    `json:"retryDelayMs"`
}

// ScheduleOutcome records execution, not rendering. Its instance/generation
// identify the execution that produced it, including after a host restart.
type ScheduleOutcome struct {
	ID           string       `json:"id"`
	AtMS         int64        `json:"atMs"`
	ExecutedAtMS int64        `json:"executedAtMs"`
	Instance     string       `json:"instance"`
	Generation   uint64       `json:"generation"`
	Outcome      string       `json:"outcome"`
	Error        *RemoteError `json:"error,omitempty"`
}

type StorageStatus struct {
	Health string `json:"health"`
	Error  string `json:"error"`
}

type Occurrence struct {
	ID                  string          `json:"id"`
	Generation          uint64          `json:"generation"`
	Index               int             `json:"index"`
	Item                json.RawMessage `json:"item"`
	Display             Display         `json:"display"`
	DisplayRevision     uint64          `json:"displayRevision"`
	Stage               string          `json:"stage"`
	Error               string          `json:"error"`
	NavigationCommitted bool            `json:"navigationCommitted"`
	Context             string          `json:"context"`
	Exhibition          string          `json:"exhibition"`
	Curator             string          `json:"curator"`
}

// Composition is the last host-submitted configuration, distinct from desired
// occurrence settings while a renderer applies a newer configuration.
type Composition struct {
	Occurrence      string  `json:"occurrence"`
	Revision        uint64  `json:"revision"`
	DisplayRevision uint64  `json:"displayRevision"`
	Display         Display `json:"display"`
}

type Display struct {
	Scaling       string          `json:"scaling"`
	Margin        json.RawMessage `json:"margin"`
	Background    string          `json:"background"`
	AutoPlay      bool            `json:"autoplay"`
	Loop          bool            `json:"loop"`
	UserOverrides bool            `json:"userOverrides"`
}

type Settings struct {
	Scaling         string   `json:"scaling"`
	Framing         string   `json:"framing"`
	Tombstone       string   `json:"tombstone"`
	TransitionMS    float64  `json:"transitionMs"`
	DurationSeconds *float64 `json:"durationSeconds"`
	Margin          float64  `json:"margin"`
	Background      string   `json:"background"`
	Rotation        int      `json:"rotation"`
	Volume          float64  `json:"volume"`
	Muted           bool     `json:"muted"`
}

type Overlay struct {
	Owner  string         `json:"owner"`
	State  string         `json:"state"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Receipt acknowledges host execution or admission, never physical output.
// Accepted operations must be followed through snapshots using Occurrence.
type Receipt struct {
	Outcome                     string  `json:"outcome"`
	Generation                  uint64  `json:"generation,omitempty"`
	Revision                    uint64  `json:"revision,omitempty"`
	Occurrence                  *string `json:"occurrence,omitempty"`
	AcceptedCompositionRevision *uint64 `json:"acceptedCompositionRevision,omitempty"`
}

// Snapshot reads host state. Its playlists are references only (PlaylistRef
// and siblings) and the document fields are empty. Fences, readiness, input and
// controls use it: they never read a playlist, and they must not depend on a
// document fetch succeeding (feral-file/feral-file#3597 review).
func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	var state Snapshot
	if err := c.Call(ctx, "state.get", nil, &state, nil); err != nil {
		return Snapshot{}, err
	}
	if err := state.Validate(); err != nil {
		return Snapshot{}, err
	}
	return state, nil
}

// SnapshotWithPlaylists reads host state with every playlist document filled
// in. Only readers of a playlist call it: the
// status poller and checkStatus.
func (c *Client) SnapshotWithPlaylists(ctx context.Context) (Snapshot, error) {
	// A reference can name a document the player replaced between the
	// snapshot and the fetch. One fresh snapshot is enough: its references
	// name what the player holds now.
	for attempt := 0; ; attempt++ {
		state, err := c.Snapshot(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		err = c.resolveDocuments(ctx, &state)
		if err == nil {
			return state, nil
		}
		var remote *RemoteError
		if attempt == 0 && errors.As(err, &remote) && remote.Code == "unknown_playlist" {
			continue
		}
		return Snapshot{}, err
	}
}

// Validate rejects identity contradictions before they can authorize an input
// target or attach a trusted verdict. Additive unknown fields remain allowed.
// CurrentItemCount is the number of items in the current playlist, read from
// its reference.
func (s Snapshot) CurrentItemCount() int {
	if s.PlaylistRef == nil {
		return 0
	}
	return s.PlaylistRef.ItemCount
}

// PlayOrder returns the shuffled play order for a current playlist of count
// items, or nil when playback follows document order. A missing or malformed
// order (an older host, or one that is not a permutation of the playlist)
// also yields nil, so callers fall back to document order instead of
// reporting or selecting a wrong work.
func (s Snapshot) PlayOrder(count int) []int {
	if !s.Shuffle || count == 0 || len(s.Order) != count {
		return nil
	}
	seen := make([]bool, count)
	for _, index := range s.Order {
		if index < 0 || index >= count || seen[index] {
			return nil
		}
		seen[index] = true
	}
	return s.Order
}

func (s Snapshot) Validate() error {
	if s.Instance == "" || s.Generation == 0 || s.Revision == 0 || s.Host != "responsive" {
		return fmt.Errorf("native player returned invalid host identity/health")
	}
	for _, occurrence := range []*Occurrence{s.Selected, s.Presented} {
		if occurrence == nil {
			continue
		}
		if occurrence.ID == "" || occurrence.Generation == 0 || occurrence.Generation > s.Generation || occurrence.Index < 0 {
			return fmt.Errorf("native player returned invalid occurrence identity")
		}
	}
	// A deferred source refresh advances the command fence while the retained
	// selection still belongs to its earlier admitted document. Its generation
	// must never be replaced by the host's when attaching verification results.
	presentedDocument := len(s.PresentedPlaylist) != 0 && string(s.PresentedPlaylist) != "null"
	presentedReference := s.PresentedPlaylistRef != nil && validDigest(s.PresentedPlaylistRef.Digest)
	if s.Presented != nil && (s.Presented.Stage != "presented" || !s.Presented.NavigationCommitted || (!presentedDocument && !presentedReference)) {
		return fmt.Errorf("native player returned incomplete presentation state")
	}
	if s.Composition != nil && (s.Presented == nil || s.Composition.Occurrence != s.Presented.ID || s.Composition.Revision == 0 || s.Composition.DisplayRevision == 0 || s.Composition.DisplayRevision > s.Presented.DisplayRevision) {
		return fmt.Errorf("native player returned inconsistent composition identity")
	}
	return nil
}

func (s Snapshot) Preconditions() *Preconditions {
	return &Preconditions{Instance: s.Instance, Generation: s.Generation}
}

// PresentationURL reports device UI state, never an artist URL or credential.
// The step=qr hint preserves older phones' claim-QR visibility inference.
type ObservedResource struct {
	URL        string            `json:"url"`
	Method     string            `json:"method"`
	Status     int               `json:"status"`
	RedirectTo string            `json:"redirectTo,omitempty"`
	MimeType   string            `json:"mimeType,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

type LiveObserved struct {
	Occurrence string             `json:"occurrence"`
	Source     string             `json:"source"`
	Entry      string             `json:"entry,omitempty"`
	Incomplete bool               `json:"incomplete,omitempty"`
	Resources  []ObservedResource `json:"resources"`
}

// WorkFilesState is feral-display's request from window.ff1.showFiles() /
// hideFiles() for the active occurrence (feral-file#3671).
type WorkFilesState struct {
	Occurrence string `json:"occurrence"`
	WorkKey    string `json:"workKey"`
	Title      string `json:"title,omitempty"`
	Visible    bool   `json:"visible"`
	Seq        uint64 `json:"seq"`
}

func (c *Client) PresentationURL(ctx context.Context) (string, error) {
	s, err := c.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	return s.PresentationURL(), nil
}

func (s Snapshot) PresentationURL() string {
	if s.Overlay != nil {
		u := url.URL{Scheme: "ff-player", Host: s.Overlay.Owner, Path: "/" + s.Overlay.State}
		if s.Overlay.Owner == "setup" && s.Overlay.State == "claim_qr" {
			u.RawQuery = "step=qr"
		}
		return u.String()
	}
	if s.Selected != nil && s.Selected.Stage == "failed" {
		return "ff-player://error/renderer"
	}
	if s.Sleeping {
		return "ff-player://sleep"
	}
	if s.Presented != nil {
		return "ff-player://artwork/" + url.PathEscape(s.Presented.ID)
	}
	if s.Selected != nil {
		return "ff-player://loading"
	}
	return "ff-player://idle"
}
