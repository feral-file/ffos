package arweave

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"
)

// DefaultEndpoints are the nodes a device reads from when its config names
// none, fastest first as measured on 2026-12-16 (docs/arweave.md "Measured
// endpoints"): both answer all three verification endpoints. The order is a
// preference, not a trust ranking: a node cannot mislead the reader, only fail
// to answer (see the package comment). arweave.net is kept because it is the
// one gateway the device already knows (contentpath.Arweave). ar-io.dev
// answered the same endpoints on that day and is left out of the defaults only
// because it was dropped from the gateway fallback on 2026-11-06 (whole-file
// requests answered 402); it can be added through config.
//
// These are gateways, and they stay for ANS-104 data items on purpose (owner,
// 2026-12-18): an item is a member of a bundle and peers know bundles, not
// items, so only a gateway maps item -> bundle (GraphQL bundledIn, x-ar-io-root-*).
// What must stay true: the device verifies id, signature and size itself, so a
// gateway can fail to answer but never forge content. Removing them needs the
// playlist to carry bundle id + offset/size (docs/arweave.md "Why ANS-104 uses a
// gateway").
var DefaultEndpoints = []string{"https://turbo-gateway.com", "https://arweave.net"}

// endpointCooldown is how long a node that failed is moved to the back.
const endpointCooldown = time.Minute

// Resolver reads ar:// works from a list of nodes, in order of preference.
type Resolver struct {
	nodes  []Node
	logger *zap.Logger

	mu      sync.Mutex
	cooling map[string]time.Time
	now     func() time.Time
}

// NewResolver builds a resolver over HTTP endpoints.
func NewResolver(endpoints []string, client *http.Client, logger *zap.Logger) *Resolver {
	if client == nil {
		client = NewHTTPClient(DefaultRequestTimeout)
	}
	nodes := make([]Node, 0, len(endpoints))
	for _, e := range endpoints {
		nodes = append(nodes, &HTTPNode{Base: e, Client: client})
	}
	return NewResolverFromNodes(nodes, logger)
}

// NewResolverFromNodes builds a resolver over any Nodes; tests use fakes.
func NewResolverFromNodes(nodes []Node, logger *zap.Logger) *Resolver {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Resolver{nodes: nodes, logger: logger, cooling: map[string]time.Time{}, now: time.Now}
}

// MergeEndpoints returns override when it names any node, else the defaults.
func MergeEndpoints(override []string, logger *zap.Logger) []string {
	if len(override) > 0 {
		return override
	}
	return DefaultEndpoints
}

// order puts nodes that are not cooling down first, otherwise in list order.
func (r *Resolver) order() []Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var warm, cold []Node
	for _, n := range r.nodes {
		if until, ok := r.cooling[n.Endpoint()]; ok && now.Before(until) {
			cold = append(cold, n)
		} else {
			warm = append(warm, n)
		}
	}
	return append(warm, cold...)
}

func (r *Resolver) cool(n Node) {
	r.mu.Lock()
	r.cooling[n.Endpoint()] = r.now().Add(endpointCooldown)
	r.mu.Unlock()
}

// Resolve reads and verifies one transaction. Answers about the work
// (ErrNotFound from every node that answered, ErrTooLarge, ErrUnsupported)
// end the read; a node that fails or fails verification is cooled and the
// next is tried. A node that serves a bad proof is logged as such: it is
// evidence, not just an outage.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*Work, error) {
	if len(r.nodes) == 0 {
		return nil, fmt.Errorf("%w: no node configured", ErrUnsupported)
	}
	var errs []error
	notFound, tooLarge := 0, 0
	for _, n := range r.order() {
		work, err := r.readFrom(ctx, n, req)
		if err == nil {
			return work, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(err, errClaimedTooLarge):
			tooLarge++
		case errors.Is(err, ErrTooLarge), errors.Is(err, ErrUnsupported):
			// A fact about the (verified) header, true on every node.
			return nil, err
		case errors.Is(err, ErrNotFound) && !errors.Is(err, errMissing):
			// A signed, verified "no data": true on every node, and the node
			// that said so did nothing wrong, so it is not cooled.
			return nil, err
		case errors.Is(err, errMissing):
			notFound++
		case errors.Is(err, ErrBadProof):
			r.logger.Warn("arweave: node served bytes that do not verify; not used",
				zap.String("endpoint", n.Endpoint()), zap.String("tx", req.TxID), zap.Error(err))
			r.cool(n)
		default:
			r.cool(n)
		}
		errs = append(errs, fmt.Errorf("%s: %w", n.Endpoint(), err))
	}
	if tooLarge > 0 && tooLarge+notFound == len(errs) {
		return nil, fmt.Errorf("%w: %w", ErrTooLarge, errors.Join(errs...))
	}
	if notFound == len(errs) {
		return nil, fmt.Errorf("%w (neither a layer-1 transaction nor an indexed data item): %w", ErrNotFound, errors.Join(errs...))
	}
	return nil, fmt.Errorf("arweave: every node failed: %w", errors.Join(errs...))
}

// readItem reads and verifies one ANS-104 data item from one node. The data
// size GraphQL states is untrusted and only saves a pointless download; the
// cap is enforced on the bytes actually read.
func (r *Resolver) readItem(ctx context.Context, n Node, req Request) (*Work, error) {
	raw, err := n.Item(ctx, req.TxID)
	if err != nil {
		return nil, err
	}
	f, err := parseItemFields(raw)
	if err != nil {
		return nil, err
	}
	if size, err := strconv.ParseInt(f.Data.Size, 10, 64); err == nil && size > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", errClaimedTooLarge, size, MaxWorkBytes)
	}
	data, err := n.Data(ctx, req.TxID, MaxWorkBytes)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxWorkBytes {
		return nil, fmt.Errorf("%w: over %d bytes", errClaimedTooLarge, MaxWorkBytes)
	}
	tags, err := VerifyItem(req.TxID, f, data)
	if err != nil {
		return nil, err
	}
	if err := refusedByTags(tags); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: the item carries no data", ErrNotFound)
	}
	return &Work{TxID: req.TxID, Body: data, ContentType: ContentTypeFromTags(tags), ReadFrom: n.Endpoint()}, nil
}

// errClaimedTooLarge is a node's unverified word that an item is over the cap.
// Unlike a signed data_size it does not end the read: the next node is asked,
// without cooling this one, and only if none does better is it ErrTooLarge.
var errClaimedTooLarge = fmt.Errorf("%w (as the node says)", ErrTooLarge)

// readFrom reads and verifies the whole transaction from one node.
func (r *Resolver) readFrom(ctx context.Context, n Node, req Request) (*Work, error) {
	raw, err := n.Header(ctx, req.TxID)
	if errors.Is(err, errMissing) {
		// Not a layer-1 transaction: most likely a bundled data item.
		return r.readItem(ctx, n, req)
	}
	if err != nil {
		return nil, err
	}
	h, err := VerifyHeader(req.TxID, raw)
	if err != nil {
		return nil, err
	}
	if err := refusedByTags(h.Tags); err != nil {
		return nil, err
	}
	if h.DataSize == 0 {
		return nil, fmt.Errorf("%w: the transaction carries no data", ErrNotFound)
	}
	// The size is signed, so it is checked before a single chunk is fetched.
	if h.DataSize > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", ErrTooLarge, h.DataSize, MaxWorkBytes)
	}
	end, size, err := n.Offset(ctx, req.TxID)
	if err != nil {
		return nil, err
	}
	if size != h.DataSize {
		return nil, fmt.Errorf("%w: offset says %d bytes, the signed header %d", ErrBadProof, size, h.DataSize)
	}
	start := end - size + 1
	// One round trip per chunk is the cost of a read (docs/arweave.md), so
	// the chunks are asked for in parallel at every maxChunkBytes step: a node
	// answers with the chunk that holds the offset, and each answer is proven
	// on its own against the signed data root. The loop below then walks the
	// data from byte 0 and takes only a chunk that starts exactly where the
	// last one ended, so what is kept still tiles the data with no gap and no
	// overlap; a chunk the parallel pass did not land on is asked for alone.
	prefetched, err := r.prefetchChunks(ctx, n, h, start)
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, h.DataSize)
	for cur := int64(0); cur < h.DataSize; {
		c, ok := prefetched[cur]
		if !ok {
			path, chunk, err := n.Chunk(ctx, start+cur)
			if err != nil {
				return nil, fmt.Errorf("chunk at %d: %w", cur, err)
			}
			p, err := VerifyChunk(h, cur, path, chunk)
			if err != nil {
				return nil, fmt.Errorf("chunk at %d: %w", cur, err)
			}
			c = verifiedChunk{data: chunk, right: p.Right}
		}
		body = append(body, c.data...)
		cur = c.right
	}
	return &Work{TxID: req.TxID, Body: body, ContentType: ContentTypeFromTags(h.Tags), ReadFrom: n.Endpoint()}, nil
}

// chunkParallelism bounds the chunk requests in flight to one node.
const chunkParallelism = 6

type verifiedChunk struct {
	data  []byte
	right int64
}

// prefetchChunks asks one node for the chunk holding every maxChunkBytes-th
// offset of the data, chunkParallelism at a time, and returns the verified
// ones by the offset they start at. The first failure ends the pass and is
// the read's error, exactly as it would be read one chunk at a time.
func (r *Resolver) prefetchChunks(ctx context.Context, n Node, h *Header, start int64) (map[int64]verifiedChunk, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
		out      = map[int64]verifiedChunk{}
		sem      = make(chan struct{}, chunkParallelism)
	)
	fail := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	for off := int64(0); off < h.DataSize; off += maxChunkBytes {
		sem <- struct{}{}
		wg.Add(1)
		go func(off int64) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			path, chunk, err := n.Chunk(ctx, start+off)
			if err != nil {
				fail(fmt.Errorf("chunk at %d: %w", off, err))
				return
			}
			p, err := VerifyChunkContaining(h, off, path, chunk)
			if err != nil {
				fail(fmt.Errorf("chunk at %d: %w", off, err))
				return
			}
			mu.Lock()
			out[p.Left] = verifiedChunk{data: chunk, right: p.Right}
			mu.Unlock()
		}(off)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}
