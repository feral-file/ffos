package playerlog

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// DefaultPath is where chromium-kiosk.service appends the player stack's
// stdout and stderr.
const DefaultPath = "/home/feralfile/.logs/chromium.log"

const (
	pollInterval = time.Second
	// maxLine bounds what one line can hold in memory; the rest of a longer
	// line is skipped. Classification reads only the line's start.
	maxLine = 4 << 10
	// maxBacklog is how far behind the follower may fall before it skips to
	// the end of the file. A log storm is then counted as lost, not replayed
	// for minutes after it ends, and a read never holds more than this.
	maxBacklog = 4 << 20
	// labelBudget caps records per label per minute. A model viewer that
	// warns every frame or a media source that retries in a loop would
	// otherwise turn one device into a stream of thousands of identical
	// records; past the cap a minute's repeats only cost local disk.
	labelBudget  = 30
	budgetWindow = time.Minute
)

// Sink receives one record per streamed line. Emit must not block.
type Sink interface {
	Emit(at time.Time, level, message string)
}

// Follower tails the player log and emits a record for each recognized line.
// It starts at the end of the file present at startup (history was already
// streamed, or predates this daemon), restarts from the beginning when the
// file is truncated (log-rotation.sh copies the file, then truncates it) or
// replaced by a new one, and waits while the file is absent. It never fails:
// I/O errors only delay the next poll.
type Follower struct {
	path  string
	sink  Sink
	poll  time.Duration
	now   func() time.Time
	ready chan struct{} // closed after the first poll; tests wait on it

	file    *os.File
	offset  int64
	partial []byte
	// skipping is set while the tail of an over-long line is discarded.
	skipping bool
	// joined is set once the file that existed at startup has been opened
	// (at its end) or seen to be absent. Until then an open joins at the end,
	// so a failed first open cannot later replay the day's file; after it,
	// any newly opened file is new and is read from its start.
	joined bool
	budget map[string]*labelWindow
}

type labelWindow struct {
	start time.Time
	count int
}

// NewFollower returns a follower of path that emits to sink.
func NewFollower(path string, sink Sink) *Follower {
	return &Follower{path: path, sink: sink, poll: pollInterval, now: time.Now, ready: make(chan struct{}), budget: map[string]*labelWindow{}}
}

// Run follows the file until ctx is done.
func (f *Follower) Run(ctx context.Context) {
	defer f.close()
	f.step()
	close(f.ready)
	ticker := time.NewTicker(f.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.step()
		}
	}
}

// step reads whatever was appended since the last poll.
func (f *Follower) step() {
	info, err := os.Stat(f.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			f.close()
			f.joined = true
		}
		return
	}
	if f.file != nil {
		open, err := f.file.Stat()
		if err != nil || !os.SameFile(open, info) {
			// Replaced: the old file is finished, the new one is read whole.
			f.close()
		}
	}
	if f.file == nil {
		file, err := os.Open(filepath.Clean(f.path))
		if err != nil {
			return
		}
		f.file, f.offset = file, 0
		if !f.joined {
			f.offset = info.Size()
			f.joined = true
		}
	}
	size := info.Size()
	if size < f.offset {
		// Truncated in place: what is there now was written after the cut.
		f.offset = 0
		f.resetLine()
	}
	if size-f.offset > maxBacklog {
		f.offset = size
		f.resetLine()
		return
	}
	if size == f.offset {
		return
	}
	buf := make([]byte, size-f.offset)
	n, err := f.file.ReadAt(buf, f.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	f.offset += int64(n)
	f.consume(buf[:n])
}

// consume splits appended bytes into lines; an unfinished last line waits
// for the next poll.
func (f *Follower) consume(data []byte) {
	at := f.now()
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			f.appendPartial(data)
			return
		}
		f.appendPartial(data[:end])
		// An over-long line is judged by its first maxLine bytes.
		if label, level, ok := classify(string(f.partial)); ok && f.allow(label, at) {
			f.sink.Emit(at, level, label)
		}
		f.resetLine()
		data = data[end+1:]
	}
}

// allow spends one of label's records for the current window.
func (f *Follower) allow(label string, at time.Time) bool {
	w := f.budget[label]
	if w == nil || at.Sub(w.start) >= budgetWindow || at.Before(w.start) {
		f.budget[label] = &labelWindow{start: at, count: 1}
		return true
	}
	if w.count >= labelBudget {
		return false
	}
	w.count++
	return true
}

func (f *Follower) appendPartial(data []byte) {
	if f.skipping {
		return
	}
	room := maxLine - len(f.partial)
	if len(data) > room {
		data = data[:room]
		f.skipping = true
	}
	f.partial = append(f.partial, data...)
}

func (f *Follower) resetLine() {
	f.partial = f.partial[:0]
	f.skipping = false
}

func (f *Follower) close() {
	if f.file != nil {
		_ = f.file.Close()
		f.file = nil
	}
	f.offset = 0
	f.resetLine()
}
