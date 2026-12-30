package commandrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// SignatureBaseline separates what the player holds from before signature
// verification was enforced. Its history and saved casts carry no signature, so
// none of it can be established: the casts are cleared once and the history
// records of that moment are never replayed. The marker is the recorded ids
// rather than a time, because an FF1's clock may be wrong at boot.
type SignatureBaseline struct {
	path string

	mu       sync.Mutex
	recorded bool
	excluded map[string]bool
}

type signatureBaselineFile struct {
	Excluded []string `json:"excluded"`
}

// NewSignatureBaseline loads the baseline at path. An absent or unreadable file
// means none is recorded yet, so Allows refuses until Record succeeds.
func NewSignatureBaseline(path string) *SignatureBaseline {
	b := &SignatureBaseline{path: path}
	raw, err := os.ReadFile(path) //nolint:gosec // a fixed controld state path
	if err != nil {
		return b
	}
	var file signatureBaselineFile
	if json.Unmarshal(raw, &file) != nil {
		return b
	}
	b.set(file.Excluded)
	return b
}

// ForgetSignatureBaseline drops the baseline while verification is off, so that
// whatever plays unchecked in the meantime is excluded when it is turned on.
func ForgetSignatureBaseline(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Allows reports whether a history record may be replayed. A nil baseline
// allows everything.
func (b *SignatureBaseline) Allows(recordID string) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.recorded && !b.excluded[recordID]
}

type playerCaller interface {
	Call(ctx context.Context, method string, params, result any, expected *playerlink.Preconditions) error
}

// Record takes the baseline once: it clears the cast and the saved boot and
// scheduled casts, reads the history ids, then saves. The history is read last
// because the player records a work when it presents: until the old cast is
// gone it can still add a record the list would miss. The cast is replaced by
// an empty list because a stopped one stays in the player, where
// playback.select starts it again. Nothing is saved unless every step
// succeeded, so a failure is taken again.
func (b *SignatureBaseline) Record(ctx context.Context, player playerCaller) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.recorded {
		return nil
	}
	for _, call := range []struct {
		method string
		params map[string]any
	}{
		{"playback.replace", map[string]any{"playlist": map[string]any{"items": []any{}}}},
		{"boot.set", map[string]any{"clear": true}},
		{"schedule.set", map[string]any{"clear": true}},
	} {
		if err := player.Call(ctx, call.method, call.params, nil, nil); err != nil {
			return fmt.Errorf("%s: %w", call.method, err)
		}
	}
	var history struct {
		Records []struct {
			RecordID string `json:"recordId"`
		} `json:"records"`
	}
	if err := player.Call(ctx, "history.list", map[string]any{}, &history, nil); err != nil {
		return fmt.Errorf("list history: %w", err)
	}
	excluded := make([]string, 0, len(history.Records))
	for _, record := range history.Records {
		excluded = append(excluded, record.RecordID)
	}
	raw, err := json.Marshal(signatureBaselineFile{Excluded: excluded})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o750); err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, b.path); err != nil {
		return err
	}
	b.set(excluded)
	return nil
}

func (b *SignatureBaseline) set(excluded []string) {
	b.excluded = make(map[string]bool, len(excluded))
	for _, id := range excluded {
		b.excluded[id] = true
	}
	b.recorded = true
}
