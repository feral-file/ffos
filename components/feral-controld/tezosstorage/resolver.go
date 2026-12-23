package tezosstorage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Endpoints maps a network alias to the public nodes read from it, in order
// of preference. Only "mainnet" is read (design D2).
type Endpoints map[string][]string

// DefaultEndpoints are the nodes a device reads from when its config names
// none. smartpy and tzkt are the nodes the onchfs reader already uses
// (onchfs.DefaultEndpoints); tzbeta answered the same bytes for the same
// big-map key on 2026-12-18. The owner's principle "no gateway written in FF
// OS" is not met for chain reads: these are public nodes, listed here as
// web3's are, and a node learns which contracts the device reads.
var DefaultEndpoints = Endpoints{
	Mainnet: {"https://mainnet.smartpy.io", "https://rpc.tzkt.io/mainnet", "https://rpc.tzbeta.net"},
}

var chainIDs = map[string]string{Mainnet: MainnetChainID}

// pinDepth is how far below the median head a read is pinned. A Tenderbake
// block with blocks built on it is final, so three deep will not be
// reorganized (stated from the Octez documentation, not measured here).
const pinDepth = 3

// maxHeadSpread is how far apart the only two reachable heads may be before
// the pin is refused (see pin).
const maxHeadSpread = 64

const (
	defaultHeadBudget    = 3 * time.Second
	defaultConfirmBudget = 5 * time.Second
	endpointCooldown     = time.Minute
)

var errWrongChain = errors.New("tezosstorage: endpoint is on another chain")

// Resolver reads a tezos-storage:// work. It is the web3 resolver's trust
// model on Tezos: one pinned block for the whole read, the pin taken from the
// median of the heads every node reports so no single node chooses it, and a
// second node asked the same question at that block. A second node that
// cannot answer — unreachable, or behind that block — is not a failure; one
// that answers differently is ErrDisagree. The residual risk is stated in the
// package comment.
type Resolver struct {
	networks map[string]*networkReader
	logger   *zap.Logger
}

// NewResolver builds a resolver over endpoints. A network with no endpoint, or
// one this package has no chain id for, is skipped.
func NewResolver(endpoints Endpoints, client *http.Client, logger *zap.Logger) *Resolver {
	if client == nil {
		client = NewHTTPClient(DefaultRequestTimeout)
	}
	r := &Resolver{networks: map[string]*networkReader{}, logger: logger}
	for network, eps := range endpoints {
		chainID, ok := chainIDs[network]
		if !ok || len(eps) == 0 {
			continue
		}
		r.networks[network] = &networkReader{
			network: network, chainID: chainID,
			endpoints: append([]string(nil), eps...),
			client:    client, logger: logger,
			cooling: map[string]time.Time{}, now: time.Now,
			confirmBudget: defaultConfirmBudget, headBudget: defaultHeadBudget,
		}
	}
	return r
}

// Networks lists the networks this resolver reads.
func (r *Resolver) Networks() []string {
	out := make([]string, 0, len(r.networks))
	for n := range r.networks {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Resolve reads the value req names. ErrNotFound, ErrTooLarge and
// ErrUnsupported are answers about the work; ErrDisagree is the nodes'; any
// other error means the work could not be read now and may be later.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*Work, error) {
	n, ok := r.networks[req.Network]
	if !ok {
		return nil, fmt.Errorf("%w: network %q is not read (only %s)", ErrUnsupported, req.Network, Mainnet)
	}
	return n.read(ctx, req)
}

type networkReader struct {
	network   string
	chainID   string
	endpoints []string
	client    *http.Client
	logger    *zap.Logger
	now       func() time.Time

	confirmBudget time.Duration
	headBudget    time.Duration

	mu      sync.Mutex
	cooling map[string]time.Time
}

func (n *networkReader) rpc(ep string) nodeRPC { return nodeRPC{endpoint: ep, client: n.client} }

func (n *networkReader) read(ctx context.Context, req Request) (*Work, error) {
	order, level, err := n.pin(ctx)
	if err != nil {
		return nil, err
	}
	var last error
	for i, ep := range order {
		body, err := n.readFrom(ctx, ep, req, level)
		if err == nil {
			work := &Work{
				Contract: req.Contract, Network: req.Network, Key: req.Key,
				Block: level, Body: body, ContentType: contentTypeFor(req.Key), ReadFrom: ep,
			}
			// The second node is compared on the stored bytes, before any
			// decoding, so the opinion is about what the chain holds.
			if err := n.confirm(ctx, order[i+1:], req, work); err != nil {
				return nil, err
			}
			dec, enc, ct, err := decode(req.Key, work.Body)
			if err != nil {
				return nil, err
			}
			work.Body, work.Encoding, work.ContentType = dec, enc, ct
			return work, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge) {
			// An answer about the work, not a failure of the node, but one
			// node's word like any other: the next reachable node is asked
			// the same question at the same block before it stands.
			return nil, n.confirmNegative(ctx, order[i+1:], req, level, ep, err)
		}
		n.logger.Warn("tezosstorage: endpoint failed; trying the next",
			zap.String("network", n.network), zap.String("endpoint", ep),
			zap.String("contract", req.Contract), zap.Error(err))
		n.cool(ep)
		last = err
	}
	if last == nil {
		last = fmt.Errorf("tezosstorage: network %s has no endpoint", n.network)
	}
	return nil, fmt.Errorf("tezosstorage: every %s endpoint failed: %w", n.network, last)
}

// readFrom is one node's whole answer at a block: the script (to find the
// %metadata big map id), then the value.
func (n *networkReader) readFrom(ctx context.Context, ep string, req Request, level int64) ([]byte, error) {
	c := n.rpc(ep)
	typ, val, err := c.storageAndType(ctx, req.Contract, level)
	if err != nil {
		return nil, err
	}
	id, err := findMetadataBigMap(typ, val)
	if err != nil {
		return nil, err
	}
	return c.bigMapValue(ctx, id, ScriptExpr(req.Key), level)
}

// confirm asks the next reachable node the whole question at the same block
// and compares. A node that cannot answer is skipped and the read stands on
// one node; a node that answers differently — different bytes, no such key,
// no metadata, a value over the cap — is ErrDisagree, because it has
// affirmatively said something else at the block the first node answered for.
func (n *networkReader) confirm(ctx context.Context, rest []string, req Request, work *Work) error {
	ctx, cancel := context.WithTimeout(ctx, n.confirmBudget)
	defer cancel()
	for _, ep := range rest {
		if ctx.Err() != nil {
			break
		}
		if err := n.checkChain(ctx, ep); err != nil {
			continue
		}
		body, err := n.readFrom(ctx, ep, req, work.Block)
		switch {
		case err == nil && bytes.Equal(body, work.Body):
			work.Confirmed, work.ConfirmedBy = true, ep
			return nil
		case err == nil:
			n.logger.Error("tezosstorage: nodes disagree on a value; the work is not shown",
				zap.String("contract", req.Contract), zap.String("first", work.ReadFrom),
				zap.String("second", ep), zap.Int64("block", work.Block))
			return fmt.Errorf("%w: %s and %s differ at block %d (sha256 %s vs %s)",
				ErrDisagree, work.ReadFrom, ep, work.Block, shortDigest(work.Body), shortDigest(body))
		case errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge):
			n.logger.Error("tezosstorage: a node answered differently about a value another node returned; the work is not shown",
				zap.String("contract", req.Contract), zap.String("answered", work.ReadFrom),
				zap.String("differs", ep), zap.Int64("block", work.Block), zap.Error(err))
			return fmt.Errorf("%w: %s returned %d bytes at block %d where %s answered: %s",
				ErrDisagree, work.ReadFrom, len(work.Body), work.Block, ep, err.Error())
		}
		// Unreachable, behind that block, or a malformed answer: no opinion.
	}
	n.logger.Info("tezosstorage: no second node confirmed the value; serving one node's answer",
		zap.String("endpoint", work.ReadFrom), zap.Int64("block", work.Block),
		zap.Bool("budget_spent", ctx.Err() != nil))
	return nil
}

// confirmNegative is confirm for a first answer that was not a value: the key
// is absent, there is no %metadata, or the value is over the cap. The next
// reachable node is asked the whole question at the same block. The same kind
// of answer stands; bytes, or another kind of negative, are ErrDisagree; a
// node that cannot answer has no opinion and the first node's answer stands
// on its own, as a first value does. So no single node can turn a work that
// exists into "not found" without the read failing visibly.
func (n *networkReader) confirmNegative(ctx context.Context, rest []string, req Request, level int64, first string, firstErr error) error {
	ctx, cancel := context.WithTimeout(ctx, n.confirmBudget)
	defer cancel()
	for _, ep := range rest {
		if ctx.Err() != nil {
			break
		}
		if err := n.checkChain(ctx, ep); err != nil {
			continue
		}
		body, err := n.readFrom(ctx, ep, req, level)
		switch {
		case err == nil:
			n.logger.Error("tezosstorage: a node returned a value where another said there is none; the work is not shown",
				zap.String("contract", req.Contract), zap.String("answered", first),
				zap.String("returned", ep), zap.Int64("block", level), zap.Error(firstErr))
			return fmt.Errorf("%w: %s answered %s at block %d, %s returned %d bytes",
				ErrDisagree, first, firstErr.Error(), level, ep, len(body))
		case errors.Is(err, ErrNotFound) && errors.Is(firstErr, ErrNotFound),
			errors.Is(err, ErrTooLarge) && errors.Is(firstErr, ErrTooLarge):
			return firstErr
		case errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge):
			return fmt.Errorf("%w: %s answered %s at block %d, %s answered %s",
				ErrDisagree, first, firstErr.Error(), level, ep, err.Error())
		}
		// Unreachable, behind that block, or a malformed answer: no opinion.
	}
	return firstErr
}

func shortDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (n *networkReader) checkChain(ctx context.Context, ep string) error {
	chain, _, err := n.rpc(ep).head(ctx)
	if err != nil {
		return err
	}
	if chain != n.chainID {
		return fmt.Errorf("%w: %s answers for %s", errWrongChain, ep, chain)
	}
	return nil
}

// pin surveys every node's head in parallel and returns the nodes that
// answered on the right chain, with the level the whole read is made at:
// pinDepth below the lower median of their heads. With three or more answers
// one lying head sits at an end of the sorted list; with two there is no
// majority, so the lower is taken and heads further apart than maxHeadSpread
// refuse the read with ErrDisagree; with one, that node's head is the pin —
// the stated residual risk. Nodes already cooling are left out while two
// others answer.
func (n *networkReader) pin(ctx context.Context) ([]string, int64, error) {
	ready, cooling := n.split()
	if len(ready)+len(cooling) == 0 {
		return nil, 0, fmt.Errorf("tezosstorage: network %s has no endpoint", n.network)
	}
	live, heads, last := n.survey(ctx, ready)
	if len(live) < 2 && len(cooling) > 0 && ctx.Err() == nil {
		more, moreHeads, err := n.survey(ctx, cooling)
		live, heads = append(live, more...), append(heads, moreHeads...)
		if err != nil {
			last = err
		}
	}
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	if len(live) == 0 {
		return nil, 0, fmt.Errorf("tezosstorage: every %s endpoint failed: %w", n.network, last)
	}
	sorted := append([]int64(nil), heads...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if len(sorted) == 2 && sorted[1]-sorted[0] > maxHeadSpread {
		return nil, 0, fmt.Errorf("%w: the two reachable %s nodes report heads %d and %d, more than %d blocks apart",
			ErrDisagree, n.network, sorted[0], sorted[1], maxHeadSpread)
	}
	level := sorted[(len(sorted)-1)/2] - pinDepth
	if level < 1 {
		level = 1
	}
	return live, level, nil
}

func (n *networkReader) survey(ctx context.Context, eps []string) ([]string, []int64, error) {
	if len(eps) == 0 {
		return nil, nil, nil
	}
	sctx, cancel := context.WithTimeout(ctx, n.headBudget)
	defer cancel()
	type answer struct {
		level int64
		err   error
	}
	answers := make([]answer, len(eps))
	var wg sync.WaitGroup
	for i, ep := range eps {
		wg.Add(1)
		go func(i int, ep string) {
			defer wg.Done()
			chain, level, err := n.rpc(ep).head(sctx)
			if err == nil && chain != n.chainID {
				err = fmt.Errorf("%w: %s answers for %s", errWrongChain, ep, chain)
			}
			answers[i] = answer{level, err}
		}(i, ep)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	var live []string
	var heads []int64
	var last error
	for i, ep := range eps {
		if a := answers[i]; a.err != nil {
			n.logger.Warn("tezosstorage: endpoint did not report its head; leaving it out of this read",
				zap.String("endpoint", ep), zap.Error(a.err))
			n.cool(ep)
			last = a.err
			continue
		}
		live = append(live, ep)
		heads = append(heads, answers[i].level)
	}
	return live, heads, last
}

func (n *networkReader) split() (ready, cooling []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	for _, ep := range n.endpoints {
		if until, ok := n.cooling[ep]; ok && now.Before(until) {
			cooling = append(cooling, ep)
			continue
		}
		ready = append(ready, ep)
	}
	return ready, cooling
}

func (n *networkReader) cool(ep string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cooling[ep] = n.now().Add(endpointCooldown)
}

// MergeEndpoints returns DefaultEndpoints with overrides applied: a network in
// overrides replaces that network's nodes. Only mainnet is read, so any other
// network named is dropped and logged. Operator input is salvaged, not
// rejected whole: a node must be an https URL with a host and no userinfo,
// query or fragment; one that is not is dropped and logged, and a network
// whose list salvages to nothing keeps its defaults.
func MergeEndpoints(overrides map[string][]string, logger *zap.Logger) Endpoints {
	out := Endpoints{}
	for network, eps := range DefaultEndpoints {
		out[network] = append([]string(nil), eps...)
	}
	for network, eps := range overrides {
		if _, ok := chainIDs[network]; !ok {
			logger.Error("tezosstorage: config names a network that is not read; ignored", zap.String("network", network))
			continue
		}
		var kept []string
		for _, ep := range eps {
			if reason := endpointProblem(ep); reason != "" {
				logger.Error("tezosstorage: config node dropped",
					zap.String("network", network), zap.String("endpoint", ep), zap.String("reason", reason))
				continue
			}
			kept = append(kept, strings.TrimSuffix(ep, "/"))
		}
		if len(kept) == 0 {
			logger.Error("tezosstorage: no usable configured node for network; keeping defaults", zap.String("network", network))
			continue
		}
		out[network] = kept
	}
	return out
}

func endpointProblem(ep string) string {
	u, err := url.Parse(ep)
	switch {
	case err != nil:
		return "not a URL"
	case u.Scheme != "https":
		return "not https"
	case u.Host == "" || u.Hostname() == "":
		return "no host"
	case u.User != nil:
		return "carries credentials in userinfo"
	case u.RawQuery != "" || u.Fragment != "":
		return "carries a query or fragment"
	}
	return ""
}
