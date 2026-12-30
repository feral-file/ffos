package tezosstorage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The wire to one Tezos node: three GETs. A caller talks to exactly one
// endpoint; nothing it returns is trusted beyond what the package comment
// claims, and every body is capped before it is read whole.

// DefaultRequestTimeout bounds one request.
const DefaultRequestTimeout = 15 * time.Second

// NewHTTPClient returns the client the callers use: a timeout per request and
// no redirects, which would take a request to a host nobody configured.
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type nodeRPC struct {
	endpoint string
	client   *http.Client
}

// tooBigError marks a body past its cap, which get does not return whole.
type tooBigError struct{ limit int }

func (e tooBigError) Error() string { return fmt.Sprintf("answer exceeds %d bytes", e.limit) }

// get returns the status and at most limit bytes of the body; a longer body is
// tooBigError, after reading limit+1 bytes and no more.
func (n nodeRPC) get(ctx context.Context, p string, limit int) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(n.endpoint, "/")+p, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("tezosstorage: %s: %w", n.endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return 0, nil, fmt.Errorf("tezosstorage: %s: %w", n.endpoint, err)
	}
	if len(b) > limit {
		return resp.StatusCode, nil, tooBigError{limit}
	}
	return resp.StatusCode, b, nil
}

// head returns the node's chain id and head level.
func (n nodeRPC) head(ctx context.Context) (string, int64, error) {
	status, b, err := n.get(ctx, "/chains/main/blocks/head/header", 1<<20)
	if err != nil {
		return "", 0, err
	}
	if status != http.StatusOK {
		return "", 0, fmt.Errorf("tezosstorage: %s: head: HTTP %d", n.endpoint, status)
	}
	var h struct {
		ChainID string `json:"chain_id"`
		Level   int64  `json:"level"`
	}
	if err := json.Unmarshal(b, &h); err != nil || h.ChainID == "" || h.Level <= 0 {
		return "", 0, fmt.Errorf("tezosstorage: %s: head: malformed answer", n.endpoint)
	}
	return h.ChainID, h.Level, nil
}

// storageAndType returns a contract's storage type and value at a block.
func (n nodeRPC) storageAndType(ctx context.Context, contract string, level int64) (typ, val node, err error) {
	p := fmt.Sprintf("/chains/main/blocks/%d/context/contracts/%s/script", level, contract)
	status, b, err := n.get(ctx, p, maxScriptBytes)
	if err != nil {
		return node{}, node{}, err
	}
	if status != http.StatusOK {
		// Not ErrNotFound on any status: a node that lacks the block answers
		// with an error too, and that is the node's failure, not the
		// contract's.
		return node{}, node{}, fmt.Errorf("tezosstorage: %s: script: HTTP %d", n.endpoint, status)
	}
	var s struct {
		Code    []node `json:"code"`
		Storage node   `json:"storage"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return node{}, node{}, fmt.Errorf("tezosstorage: %s: script: %w", n.endpoint, err)
	}
	for _, c := range s.Code {
		if c.Prim == "storage" && len(c.Args) == 1 {
			return c.Args[0], s.Storage, nil
		}
	}
	return node{}, node{}, fmt.Errorf("tezosstorage: %s: script: no storage type", n.endpoint)
}

// bigMapValue returns the bytes stored under expr in big map id at a block.
// 404 is an absent key (measured on three nodes, empty body), reported as
// ErrNotFound: the caller has already read this block's script from the same
// node, so the block exists there.
func (n nodeRPC) bigMapValue(ctx context.Context, id, expr string, level int64) ([]byte, error) {
	for _, c := range id {
		if c < '0' || c > '9' {
			return nil, fmt.Errorf("tezosstorage: %s: big map id %q is not a number", n.endpoint, id)
		}
	}
	p := fmt.Sprintf("/chains/main/blocks/%d/context/big_maps/%s/%s", level, id, expr)
	// hex is twice the bytes; the JSON around it is small.
	status, b, err := n.get(ctx, p, 2*MaxWorkBytes+1024)
	var big tooBigError
	if errors.As(err, &big) {
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, MaxWorkBytes)
	}
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: key is absent from big map %s", ErrNotFound, id)
	default:
		return nil, fmt.Errorf("tezosstorage: %s: big map: HTTP %d", n.endpoint, status)
	}
	var v struct {
		Bytes *string `json:"bytes"`
	}
	if err := json.Unmarshal(b, &v); err != nil || v.Bytes == nil {
		return nil, fmt.Errorf("tezosstorage: %s: big map value is not bytes", n.endpoint)
	}
	out, err := hex.DecodeString(*v.Bytes)
	if err != nil {
		return nil, fmt.Errorf("tezosstorage: %s: big map value is not hex", n.endpoint)
	}
	if len(out) > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", ErrTooLarge, len(out), MaxWorkBytes)
	}
	return out, nil
}
