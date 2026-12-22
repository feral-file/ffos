package offlinecache

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"slices"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
)

// The IPFS half of the device-local materializer (feral-file#3599, #3661).
// See devicelocal.go for the machinery and contentpath/ipfs.go for the
// address. It differs from the chain readers in four ways:
//
//   - A work can be far larger than memory, so it is staged on disk and
//     copied into the store once whole and checked.
//   - It can take minutes, so it has its own slots, taken in play order, and
//     no deadline: only a read that receives nothing ends.
//   - Its record does not expire. The bytes cannot change under their
//     address, and reading them again could fail because every holder is
//     gone. Space is reclaimed by least recent play, like any record.
//   - A read that fails is tried again while the work is on the playlist:
//     who holds a file, and who can be reached, changes by the minute.

// IPFSReader fetches a verified work into a folder (ipfs.Reader).
type IPFSReader interface {
	// gateway is the one the playlist named for the work, "" for none.
	Fetch(ctx context.Context, ref contentpath.IPFSRef, gateway, dir string) (*ipfs.Tree, error)
}

// ipfsConcurrentJobs bounds works fetched at once. Three is what the office
// FF1 was measured with while it played.
const ipfsConcurrentJobs = 3

// ipfsSelectedJobs is the slot kept for the work the viewer selected
// (Prioritize). A work nobody holds keeps its slot until ipfsStall passes,
// longer than the player waits before it moves on, so three of them would
// otherwise keep the selected work from starting at all (feral-file#3673).
const ipfsSelectedJobs = 1

// ipfsSelectedRetryEvery is the least time between two retries of one work
// that selecting it brings forward.
var ipfsSelectedRetryEvery = 5 * time.Minute

// ipfsFreshUntil is the expiry of a record that has none. The store and the
// player both read a record without a date as one to replace.
var ipfsFreshUntil = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ipfsRetryDelays space out reads of a work that failed; the last one repeats.
var ipfsRetryDelays = []time.Duration{15 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute}

// ipfsFailure is a work whose last read failed.
type ipfsFailure struct {
	reads int
	// retry is the pending read. nil while that read runs, and for good when
	// the content itself is the problem or does not fit the store: reading it
	// again would download it again only to refuse it again.
	retry *time.Timer
	// noRoom is a final failure of the playlist, not of the work: another
	// playlist may leave room for it.
	noRoom bool
	// selectedAt is when selecting the work last brought its retry forward
	// (Prioritize).
	selectedAt time.Time
}

// errDisplaced ends a running read of a work the viewer selected and then
// left, while its slot is the one kept for the selection.
var errDisplaced = errors.New("device-local: another work is selected now")

// displace ends job's read when it holds the kept slot and is no longer the
// selection, so the work selected now can start (feral-file#3673). The job
// queues again as an ordinary read. A job that is not over the ordinary
// bound just carries on as one.
func (m *DeviceLocalMaterializer) displace(job *deviceLocalJob) {
	if job.cancel == nil || job.foreground.Load() || !m.ipfsAdmission.over() || !job.kept.Swap(false) {
		return
	}
	job.cancel(errDisplaced)
}

// errNoLongerPlaying ends a read, queued or running, whose playlist has gone.
var errNoLongerPlaying = errors.New("device-local: the work is no longer on the playlist")

var ipfsFetches = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "ipfs_work_fetches_total",
	Help: "Works read by content address, by result: ready, not_found, too_large, stalled, disk_full, failed.",
}, []string{"result"})

// IPFSMetrics are the collectors this file reports through. No label names a
// work: the fleet's numbers must not say what anyone has on the wall.
func IPFSMetrics() []prometheus.Collector { return []prometheus.Collector{ipfsFetches} }

// maxAddressed bounds AddressedSource's memory: two of the longest lists.
const maxAddressed = 20000

// AddressedSource is the device-local source of an IPFS work, whether or not
// the user also downloaded it. Remembered, because media health asks for every
// item of the list on every status poll and a list can hold ten thousand.
func (m *DeviceLocalMaterializer) AddressedSource(source string) (string, bool) {
	if m.ipfs == nil {
		return "", false
	}
	m.addressedMu.Lock()
	defer m.addressedMu.Unlock()
	local, known := m.addressed[source]
	if !known {
		local, _ = contentpath.IPFSLocalSource(source)
		if len(m.addressed) >= maxAddressed || m.addressed == nil {
			m.addressed = map[string]string{}
		}
		m.addressed[source] = local
	}
	return local, local != ""
}

// LocalSource is the device-local source the device reads source from by
// content address. ok is false for any other source, and for a work the user
// downloaded under its own source: that copy is theirs, and it plays.
func (m *DeviceLocalMaterializer) LocalSource(source string) (string, bool) {
	local, ok := m.AddressedSource(source)
	if !ok {
		return "", false
	}
	if rec, err := m.store.LoadItem(SourceKey(source)); err == nil && rec != nil && !rec.Automatic {
		return "", false
	}
	return local, true
}

// deviceRead returns items with every work read by content address under its
// device-local source. The caller's slice is left as it was.
func (m *DeviceLocalMaterializer) deviceRead(items []dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	out, copied := items, false
	for i := range items {
		local, ok := m.LocalSource(items[i].Source)
		if !ok {
			continue
		}
		if !copied {
			out, copied = slices.Clone(items), true
		}
		out[i].Source = local
	}
	return out
}

// Prioritize puts waiting reads in play order from the work the viewer
// selected: loading, the source of the one loading behind the work on screen,
// or the work at index, the one on screen, when loading is "". Without it a
// viewer who jumps to the far end of a long list would wait for everything
// before it. The selected work itself goes ahead of the rest, in the slot kept
// for it (ipfsSelectedJobs).
//
// loading is a source because items can be the document of the work on
// screen, which a playlist update may have replaced since: the selection is
// then at another place in items, or not in it. Not in it, it still goes
// first, and the rest stay in order from index.
//
// It also starts the read of the selected work when nothing has: a cast
// restored after a restart and the next day of a dated playlist come up without
// a display request, and a pass over the playlist waits for one of its works
// to be on screen, which without a read none ever is.
func (m *DeviceLocalMaterializer) Prioritize(items []dp1playlist.PlaylistItem, index int, loading string) {
	if m.ipfs == nil || index < 0 || index >= len(items) {
		return
	}
	selected, _ := contentpath.IPFSLocalSource(items[index].Source)
	if loading != "" {
		selected, _ = contentpath.IPFSLocalSource(loading)
		listed := false
		for i := range items {
			if local, ok := contentpath.IPFSLocalSource(items[i].Source); ok && local == selected {
				index, listed = i, true
				break
			}
		}
		if m.unread(loading) {
			if listed {
				m.Ensure(m.base, slices.Concat(items[index:], items[:index]), 0)
			} else {
				m.mu.Lock()
				m.active = map[string]bool{SourceKey(selected): true}
				m.selected = selected
				m.mu.Unlock()
				m.start(dp1playlist.PlaylistItem{Source: selected}, false, 0)
			}
		}
	}
	m.mu.Lock()
	var waiting []*deviceLocalJob
	for _, job := range m.inflight {
		waiting = append(waiting, job)
	}
	retrying := len(m.failures) > 0
	m.mu.Unlock()
	if len(waiting) == 0 && !retrying {
		return
	}
	// The whole list counts, not only its length and position: a list
	// replaced by one of the same length, or reordered, ranks afresh. Hashed
	// only while reads wait, since this runs on every status poll.
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d\x00%s\x00", index, selected)
	for i := range items {
		_, _ = h.Write([]byte(items[i].Source))
		_, _ = h.Write([]byte{0})
	}
	key := h.Sum64()
	m.mu.Lock()
	seen := m.playing == key
	m.playing = key
	m.mu.Unlock()
	if seen {
		return
	}
	ranks := make(map[string]int64, len(items))
	active := make(map[string]bool, len(items)+1)
	active[SourceKey(selected)] = true // it may be on another list than items
	for i := range items {
		// Last first, so a work listed twice keeps its sooner place.
		n := len(items) - 1 - i
		if local, ok := contentpath.IPFSLocalSource(items[(index+n)%len(items)].Source); ok {
			ranks[local] = int64(n)
			active[SourceKey(local)] = true
		}
	}
	m.mu.Lock()
	m.active = active
	m.selected = selected
	// A selected work that failed earlier is tried again now, not at its
	// time, which can be half an hour away. Once per ipfsSelectedRetryEvery
	// for a work: the player selects every work in turn as it plays, and
	// one nobody holds must not be read again on each round.
	if f := m.failures[SourceKey(selected)]; f != nil && selected != "" && f.retry != nil &&
		m.now().Sub(f.selectedAt) >= ipfsSelectedRetryEvery && f.retry.Stop() {
		f.selectedAt = m.now()
		f.retry.Reset(0)
	}
	m.mu.Unlock()
	for _, job := range waiting {
		if rank, ok := ranks[job.source]; ok {
			job.rank.Store(rank)
		}
		if contentpath.DeviceLocalSourceScheme(job.source) == contentpath.SchemeIPFS {
			job.foreground.Store(job.source == selected)
			m.displace(job)
		}
	}
	m.dropUnwanted()
}

// unread reports whether the device has to read source and nothing has started:
// it is not stored, being read, or waiting for its own retry.
func (m *DeviceLocalMaterializer) unread(source string) bool {
	local, ok := m.LocalSource(source)
	if !ok || m.fresh(local, deviceLocalRefreshWithin) {
		return false
	}
	key := SourceKey(local)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inflight[key] == nil && m.failures[key] == nil
}

// dropUnwanted ends every IPFS read whose work is on no list any more, and
// forgets such works' failures. A running read has to end too: three large
// works nobody will watch would otherwise hold every slot for as long as
// they take. What they fetched stays in the node's cache.
func (m *DeviceLocalMaterializer) dropUnwanted() {
	m.mu.Lock()
	for key, job := range m.inflight {
		if job.cancel != nil && !m.protected[key] && !m.active[key] {
			job.cancel(errNoLongerPlaying)
		}
	}
	for key, f := range m.failures {
		if !m.protected[key] && !m.active[key] {
			f.stop()
			delete(m.failures, key)
		}
	}
	m.mu.Unlock()
	m.ipfsAdmission.wake()
}

func (f *ipfsFailure) stop() {
	if f.retry != nil {
		f.retry.Stop()
	}
}

// failed reports whether source's last read failed and its own retry, if it
// has one, decides when it is read again.
func (m *DeviceLocalMaterializer) failed(source string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failures[SourceKey(source)] != nil
}

// ForgetFailures makes the next Ensure read every work that failed, as if for
// the first time. For a cast: the viewer asked for the work again.
func (m *DeviceLocalMaterializer) ForgetFailures() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.failures {
		f.stop()
	}
	clear(m.failures)
}

// wanted reports whether the work is on the list last passed to Ensure or on
// the one the player last reported: a refused cast leaves the reads of the
// list on screen running.
func (m *DeviceLocalMaterializer) wanted(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.protected[key] || m.active[key]
}

// retryLater records a failed read and starts it again after a pause, unless
// the content itself is the problem or the playlist has moved on.
func (m *DeviceLocalMaterializer) retryLater(item dp1playlist.PlaylistItem, failed *deviceLocalJob) {
	err := failed.err
	if errors.Is(err, errDeviceLocalCleared) {
		return
	}
	key := SourceKey(item.Source)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.protected[key] && !m.active[key] {
		return
	}
	f := m.failures[key]
	if f == nil {
		f = &ipfsFailure{}
		m.failures[key] = f
	}
	f.stop()
	f.retry, f.noRoom = nil, errors.Is(err, errPlaylistFillsStore)
	if errors.Is(err, ipfs.ErrNotFound) || errors.Is(err, errNothingToOpen) || errors.Is(err, ipfs.ErrTooLarge) || f.noRoom {
		return
	}
	delay := ipfsRetryDelays[min(f.reads, len(ipfsRetryDelays)-1)]
	f.reads++
	f.retry = time.AfterFunc(delay, func() {
		// RetryNow can bring this forward to before the failed job has left
		// inflight; start would then join that job instead of reading again.
		select {
		case <-failed.done:
		case <-m.base.Done():
			return
		}
		// A later cast may have stored the work in the meantime. Reading it
		// again would cost a slot, the staging space, and perhaps older works
		// reclaimed to make room.
		stored := m.fresh(item.Source, deviceLocalRefreshWithin)
		m.mu.Lock()
		current := m.failures[key] == f
		if current {
			f.retry = nil
			if stored {
				delete(m.failures, key)
			}
		}
		m.mu.Unlock()
		if current && !stored {
			m.start(item, false, int(failed.rank.Load()))
		}
	})
}

// RetryNow starts every read waiting to be retried at once, instead of at its
// time. The waits grow to half an hour, which is right while nobody has a
// work and far too long once the peer that has it is back.
func (m *DeviceLocalMaterializer) RetryNow() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.failures {
		// Stop fails for a timer that has fired: its retry is under way.
		if f.retry != nil && f.retry.Stop() {
			f.retry.Reset(0)
		}
	}
}

// IPFSPeering reports the permanent peers the node is connected to
// (ipfs.Reader).
type IPFSPeering interface {
	PeeringConnected(ctx context.Context) ([]string, error)
}

// ipfsPeeringPoll is how often the node is asked which permanent peers it has.
var ipfsPeeringPoll = 15 * time.Second

// ipfsPeerRetryEvery is the least time between two retries a reconnection
// brings forward. A peer that trims its connections drops and redials an FF1
// every minute or so (prod-02 did, at kubo's default limits); without a floor
// every waiting read would start again on each redial, and a work that peer
// does not hold would be read once a minute.
var ipfsPeerRetryEvery = 5 * time.Minute

// watchPeering retries the waiting reads when a permanent peer connects that
// was not connected at the last look, which includes the node itself coming
// back, at most once per ipfsPeerRetryEvery: a reconnection inside that time
// is kept and acted on when it ends. Kubo reconnects to such a peer by itself; nothing else tells
// the waiting reads.
func (m *DeviceLocalMaterializer) watchPeering(p IPFSPeering, every, retryEvery time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	var last map[string]bool
	var retried time.Time
	pending := false // a reconnection seen inside the window, not yet acted on
	for {
		select {
		case <-m.base.Done():
			return
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(m.base, every)
		ids, err := p.PeeringConnected(ctx)
		cancel()
		if err != nil {
			last = nil // the node is away; whoever is there when it returns is new
			continue
		}
		now := make(map[string]bool, len(ids))
		back := false
		for _, id := range ids {
			now[id] = true
			back = back || (last != nil && !last[id])
		}
		if last == nil && len(ids) > 0 {
			back = true
		}
		last = now
		pending = pending || back
		// Acted on once the window opens, while a permanent peer is there:
		// one that came back inside the window and stayed must not wait for
		// the ordinary retry, up to half an hour.
		if pending && len(ids) > 0 && (retried.IsZero() || time.Since(retried) >= retryEvery) {
			retried, pending = time.Now(), false
			m.logger.Info("ipfs: a permanent peer connected; retrying waiting reads")
			m.RetryNow()
		}
	}
}

// ipfsWork fetches the work source names and returns what replay serves it
// from. done removes the staged files.
func (m *DeviceLocalMaterializer) ipfsWork(ctx context.Context, source string) (resources []Resource, blobs map[string]blobBody, done func(), err error) {
	done = func() {}
	defer func() {
		if !errors.Is(context.Cause(ctx), errNoLongerPlaying) {
			ipfsFetches.WithLabelValues(ipfsResult(err)).Inc()
		}
	}()
	ref, ok := contentpath.ParseIPFSSourceURL(source)
	if !ok {
		return nil, nil, done, fmt.Errorf("ipfs: not a device-local IPFS source")
	}
	if m.ipfs == nil {
		return nil, nil, done, fmt.Errorf("%w: ipfs", errNoResolver)
	}
	if err := os.MkdirAll(m.staging, 0o700); err != nil {
		return nil, nil, done, fmt.Errorf("ipfs: creating the staging folder: %w", err)
	}
	dir, err := os.MkdirTemp(m.staging, "work-")
	if err != nil {
		return nil, nil, done, fmt.Errorf("ipfs: creating a staging folder: %w", err)
	}
	done = func() {
		if err := os.RemoveAll(dir); err != nil {
			m.logger.Warn("device-local: removing staged files failed", zap.Error(err))
		}
	}
	tree, err := m.fetchWithRoom(ctx, ref, source, dir)
	if err != nil {
		return nil, nil, done, err
	}
	removeStaged := done
	done = func() {
		removeStaged()
		tree.Release()
	}
	blobs = make(map[string]blobBody, len(tree.Files))
	files := make(map[string]treeFile, len(tree.Files))
	for p, f := range tree.Files {
		blobs[f.SHA256] = blobBody{file: f.Disk}
		files[p] = treeFile{sha: f.SHA256, contentType: f.ContentType}
	}
	resources, err = treeResources(ref.Origin(), ref.Path, source, files, ipfsFreshUntil)
	return resources, blobs, done, err
}

// ipfsReclaimRounds bounds how often one read makes room and starts again.
// What was already read comes back from the node's own cache.
const ipfsReclaimRounds = 3

// fetchWithRoom fetches ref, dropping older works while the disk is too full
// for it: oldest played first, never one the current playlist shows.
func (m *DeviceLocalMaterializer) fetchWithRoom(ctx context.Context, ref contentpath.IPFSRef, source, dir string) (*ipfs.Tree, error) {
	m.mu.Lock()
	gateway := m.gateways[SourceKey(source)]
	m.mu.Unlock()
	for round := 0; ; round++ {
		tree, err := m.ipfs.Fetch(ctx, ref, gateway, dir)
		var full *ipfs.DiskFullError
		if !errors.As(err, &full) || round == ipfsReclaimRounds || !m.reclaim(full.Need, SourceKey(source)) {
			return tree, err //nolint:wrapcheck // already names itself
		}
		// The reader needs an empty folder.
		if err := os.RemoveAll(dir); err != nil {
			return nil, fmt.Errorf("ipfs: emptying the staging folder: %w", err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, fmt.Errorf("ipfs: creating a staging folder: %w", err)
		}
	}
}

// reclaim evicts records until about need bytes are free again, and reports
// whether it evicted any.
func (m *DeviceLocalMaterializer) reclaim(need int64, keep string) bool {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	m.mu.Lock()
	protected := m.protected
	m.mu.Unlock()
	evicted := false
	for _, r := range m.deviceLocalRecords() {
		if need <= 0 {
			break
		}
		if r.key == keep || protected[r.key] {
			continue
		}
		if err := m.evict(r.source); err != nil {
			m.logger.Warn("device-local: evicting a record to make room failed", zap.Error(err))
			break
		}
		m.logger.Info("device-local: evicted an older work to make room", zap.String("source", truncateSourceForLog(r.source)))
		need -= r.bytes
		evicted = true
	}
	return evicted
}

func ipfsResult(err error) string {
	switch {
	case err == nil:
		return "ready"
	case errors.Is(err, ipfs.ErrNotFound), errors.Is(err, errNothingToOpen):
		return "not_found"
	case errors.Is(err, ipfs.ErrTooLarge):
		return "too_large"
	case errors.Is(err, ipfs.ErrStalled):
		return "stalled"
	case errors.Is(err, ipfs.ErrDiskFull):
		return "disk_full"
	default:
		return "failed"
	}
}
