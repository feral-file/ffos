package ipfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// When no peer delivers, the work is asked for over HTTPS. Some networks let
// nothing out but ports 80 and 443, and some holders (Pinata, Filebase) serve
// gateways but hand no blocks to other nodes.
//
// A gateway is still trusted for nothing. It is asked for a CAR, the blocks
// themselves, and those go into the node, which checks each one against its
// hash and refuses the archive at the first that differs. The work is then
// read from the node like any other, under the same limits. A gateway that
// only serves web pages answers something else and is passed over.

// HTTPClient makes the gateway requests. It must refuse private addresses: a
// playlist can name the gateway.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

const carType = "application/vnd.ipld.car"

// UseGateways gives the reader the gateways (https origins) to ask, in order,
// when peers do not deliver. Call it before the first Fetch.
func (r *Reader) UseGateways(web HTTPClient, origins []string) {
	r.web, r.gateways = web, origins
}

var errHedgeLoaded = errors.New("ipfs: hedged gateway blocks imported")

// fetchHedged lets peers run alone until the work is foregrounded and
// Limits.SelectedGatewayDelay has elapsed since Fetch started, then streams
// hash-verified entity CAR blocks from gateways into the local node in
// parallel. Fast peer reads finish before the delay and never touch a gateway;
// cold or slow-dripping third-party IPFS works finish as soon as a gateway
// imports the verified blocks into the node.
func (r *Reader) fetchHedged(ctx context.Context, foreground <-chan struct{}, ref contentpath.IPFSRef, gateways []string, dir string) (*Tree, error) {
	started := time.Now()
	delay := r.limits.SelectedGatewayDelay
	if r.limits.PeerWait > 0 && r.limits.PeerWait < delay {
		delay = r.limits.PeerWait
	}
	peerCtx, peerCancel := context.WithCancelCause(ctx)
	defer peerCancel(nil)

	hedgeCtx, hedgeCancel := context.WithCancel(ctx)
	type hedgeOutcome struct {
		loadedIdx int
		exhausted bool
		diskFull  error
	}
	out := hedgeOutcome{loadedIdx: -1}
	hedgeDone := make(chan struct{})
	go func() {
		defer close(hedgeDone)
		select {
		case <-foreground:
		case <-hedgeCtx.Done():
			return
		}
		if wait := delay - time.Since(started); wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-hedgeCtx.Done():
				return
			}
		}
		target := ref.CID
		if ref.Path != "" {
			target += "/" + ref.Path
		}
		for i, origin := range gateways {
			err := r.load(hedgeCtx, origin+"/ipfs/"+target+"?format=car&dag-scope=entity", r.limits.MaxFileBytes, dir)
			if errors.Is(err, ErrDiskFull) {
				out.diskFull = err
				peerCancel(err)
				return
			}
			if err == nil {
				out.loadedIdx = i
				peerCancel(errHedgeLoaded)
				return
			}
			if hedgeCtx.Err() != nil {
				return
			}
		}
		out.exhausted = true
	}()
	defer func() {
		hedgeCancel()
		<-hedgeDone
	}()

	tree, err := r.attempt(peerCtx, ref, dir, r.limits.PeerWait)
	if err == nil {
		return tree, nil
	}
	cause := context.Cause(peerCtx)
	if errors.Is(cause, ErrDiskFull) {
		return nil, cause
	}
	hedged := errors.Is(cause, errHedgeLoaded)
	if !hedged && !errors.Is(err, ErrStalled) {
		return nil, err
	}

	if !hedged {
		// If peers stalled before this work was ever selected, stop waiting on
		// foreground promotion and run the standard sequential gateway pass.
		select {
		case <-foreground:
		default:
			hedgeCancel()
			<-hedgeDone
			if tree, err = r.fetchByGateway(ctx, ref, gateways, dir); !errors.Is(err, ErrStalled) {
				return tree, err
			}
			return r.attempt(ctx, ref, dir, r.limits.Stall)
		}
	}

	// Wait for the active hedge pass (already closed when hedged, or still
	// streaming a CAR after PeerWait elapsed).
	<-hedgeDone
	if out.diskFull != nil {
		return nil, out.diskFull
	}
	if out.loadedIdx >= 0 {
		// The entity CAR blocks are now verified in the node's blockstore.
		tree, err = r.attempt(ctx, ref, dir, r.limits.PeerWait/4)
		if !errors.Is(err, ErrStalled) {
			return tree, err
		}
		// A folder/HTML work needs more than dag-scope=entity: finish this
		// gateway with dag-scope=all, then try any remaining gateways.
		if tree, err = r.fetchByGatewayFrom(ctx, ref, gateways, out.loadedIdx, true, dir); !errors.Is(err, ErrStalled) {
			return tree, err
		}
		return r.attempt(ctx, ref, dir, r.limits.Stall)
	}
	if out.exhausted {
		return r.attempt(ctx, ref, dir, r.limits.Stall)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return r.attempt(ctx, ref, dir, r.limits.Stall)
}

// fetchByGateway puts the work's blocks into the node from one gateway after
// another until the work can be read. An archive the node accepted can still
// lack blocks, so only reading the work settles it. It returns ErrStalled when
// no gateway brought the whole work.
func (r *Reader) fetchByGateway(ctx context.Context, ref contentpath.IPFSRef, gateways []string, dir string) (*Tree, error) {
	return r.fetchByGatewayFrom(ctx, ref, gateways, 0, false, dir)
}

func (r *Reader) fetchByGatewayFrom(ctx context.Context, ref contentpath.IPFSRef, gateways []string, startIdx int, skipFirstEntity bool, dir string) (*Tree, error) {
	target := ref.CID
	if ref.Path != "" {
		target += "/" + ref.Path
	}
	for i := startIdx; i < len(gateways); i++ {
		origin := gateways[i]
		// What the address names comes first: a file can sit in a folder of
		// thousands. Only a work that turns out to need its folder stalls again.
		asks := []struct {
			query string
			limit int64
		}{
			{target + "?format=car&dag-scope=entity", r.limits.MaxFileBytes},
			{ref.CID + "?format=car&dag-scope=all", r.limits.MaxTreeBytes},
		}
		if i == startIdx && skipFirstEntity {
			asks = asks[1:]
		}
		for _, ask := range asks {
			if err := r.load(ctx, origin+"/ipfs/"+ask.query, ask.limit, dir); errors.Is(err, ErrDiskFull) {
				return nil, err // no gateway can help; the caller can make room
			} else if err != nil {
				break
			}
			// What was asked for is in the node now, so a stall means the work
			// needs more, not that a peer is slow.
			tree, err := r.attempt(ctx, ref, dir, r.limits.PeerWait/4)
			if !errors.Is(err, ErrStalled) {
				return tree, err
			}
		}
	}
	return nil, ErrStalled
}

// load streams one CAR from a gateway into the node.
func (r *Reader) load(ctx context.Context, from string, limit int64, dir string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := &watch{timer: time.AfterFunc(r.limits.PeerWait, func() { cancel(ErrStalled) }), stall: r.limits.PeerWait}
	defer w.timer.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil) //nolint:gosec // G704: the client is the source guard
	if err != nil {
		return fmt.Errorf("ipfs: %w", err)
	}
	req.Header.Set("Accept", carType)
	resp, err := r.web.Do(req)
	if err != nil {
		return fmt.Errorf("ipfs: asking a gateway: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	if t, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); resp.StatusCode != http.StatusOK || t != carType {
		return fmt.Errorf("ipfs: the gateway answered %s, %q", resp.Status, resp.Header.Get("Content-Type"))
	}

	// The blocks add a little to the bytes of the work.
	body := &io.LimitedReader{R: &progressReader{r: resp.Body, w: w}, N: limit + limit/16}
	pr, pw := io.Pipe()
	form := multipart.NewWriter(pw)
	copied := make(chan error, 1)
	go func() {
		part, err := form.CreateFormFile("file", "work.car")
		if err == nil {
			// The node writes them to the volume the store is on.
			_, err = io.Copy(&guardedWriter{w: part, r: r, dir: dir}, body)
		}
		if err == nil && body.N <= 0 {
			err = ErrTooLarge
		}
		if err == nil {
			err = form.Close()
		}
		pw.CloseWithError(err)
		copied <- err
	}()

	q := url.Values{"pin-roots": {"false"}, "fast-provide-root": {"false"}, "silent": {"true"}}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"dag/import?"+q.Encode(), pr)
	if err != nil {
		return fmt.Errorf("ipfs: %w", err)
	}
	post.Header.Set("Content-Type", form.FormDataContentType())
	done, err := r.client.Do(post)
	_ = pr.Close() // ends the copy above if the node stopped reading
	if cerr := <-copied; errors.Is(cerr, ErrDiskFull) {
		if err == nil {
			_ = done.Body.Close()
		}
		return cerr
	}
	if err != nil {
		return fmt.Errorf("ipfs: giving the node the blocks: %w", err)
	}
	defer done.Body.Close() //nolint:errcheck // read-only
	if _, err := io.Copy(io.Discard, io.LimitReader(done.Body, 1<<20)); err != nil {
		return fmt.Errorf("ipfs: giving the node the blocks: %w", err)
	}
	if msg := done.Trailer.Get("X-Stream-Error"); done.StatusCode != http.StatusOK || msg != "" {
		return fmt.Errorf("ipfs: the node refused the blocks: %s %s", done.Status, msg)
	}
	return nil
}
