// Package tezosstorage reads a work that is one value of a Tezos contract's
// `%metadata` big map, addressed by a TZIP-16 `tezos-storage://` URI
// (feral-file#3599; design: docs/tezos-storage.md).
//
//	tezos-storage://<KT1>.<network>/<key>
//
// The value is the work as delivered: no PACK, no quoting, and no URI inside
// it is followed (design D1). One exception, amendment 10: a value that
// starts with the gzip magic bytes is gunzipped, because the contracts
// measured on mainnet store their works that way and publish no header. The player holds no key name and no
// contract.
//
// # What is and is not guaranteed
//
// A big-map value has no content address, so — like web3 and unlike onchfs —
// the bytes cannot prove themselves. The guarantee is the chain's consensus
// reached through a node, and the reader does what the web3 reader does and no
// more: every call of one read is made at one block taken pinDepth below the
// median of the heads the nodes report, and a second node is asked the same
// question at that block, where one answers, whether the first answered with
// bytes or with "absent", "no %metadata" or "too large". A different answer
// fails the read with ErrDisagree, so one node cannot make a work that exists
// read as not found while another reachable node holds it. The residual risk is one reachable node that lies while
// every other is unreachable.
//
// This also means the owner's principle "no gateway written in FF OS" is NOT
// met for chain reads: the device ships a list of public Tezos nodes
// (DefaultEndpoints), as onchfs and web3 do for theirs.
package tezosstorage

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/mr-tron/base58"
	"golang.org/x/crypto/blake2b"

	"github.com/feral-file/ffos-user/components/feral-controld/web3"
)

// Errors a read ends with. ErrNotFound, ErrTooLarge and ErrUnsupported are
// answers about the work; anything else is a failure of a node and another
// node may do better.
var (
	// ErrNotFound means the contract has no TZIP-16 `%metadata`
	// (big_map string bytes), or the key is absent from it.
	ErrNotFound = errors.New("tezosstorage: no value at that key")
	// ErrBadEncoding means a value starts with the gzip magic bytes but does
	// not decode as gzip.
	ErrBadEncoding = errors.New("tezosstorage: value is not valid gzip")
	// ErrTooLarge means the value, or its gunzipped form, exceeds MaxWorkBytes.
	ErrTooLarge = errors.New("tezosstorage: value is too large")
	// ErrDisagree means two nodes answered differently for the same read at
	// the same block. With no content address there is nothing to decide
	// between them, so the read fails.
	ErrDisagree = errors.New("tezosstorage: nodes disagree on the value")
	// ErrUnsupported means the URI asks for something this reader does not do:
	// a network other than mainnet (design D2).
	ErrUnsupported = errors.New("tezosstorage: unsupported tezos-storage:// URI")
)

// MaxWorkBytes bounds one value (design D5). A Tezos operation is capped near
// 32 KiB, so one big-map value is small; a bound far above the real maximum
// only exists to stop a hostile node.
const MaxWorkBytes = 1 << 20

// maxScriptBytes caps a contract's script answer, the largest one a read
// takes: the whole contract code plus its storage. The Tezos Mandala contract
// measures about 110 KiB.
const maxScriptBytes = 8 << 20

// Mainnet is the only network read, and MainnetChainID its chain id.
const (
	Mainnet        = "mainnet"
	MainnetChainID = "NetXdQprcVkpaWU"
)

// Request is one tezos-storage:// reference, as contentpath parsed it.
type Request struct {
	// Contract is the KT1 address.
	Contract string
	// Network is the lower-case alias from the host.
	Network string
	// Key is the decoded key in the contract's %metadata.
	Key string
}

// Work is a value read from chain.
type Work struct {
	Contract string
	Network  string
	Key      string
	// Block is the level every call of the read was made at.
	Block int64
	// Body is the value's bytes: as delivered, or gunzipped when Encoding is
	// "gzip".
	Body []byte
	// Encoding is "gzip" when Body is the decompressed form of the stored
	// value, "" otherwise. It is the only codec the reader knows.
	Encoding string
	// ContentType comes from the key's extension, default text/html
	// (design D4): a big-map value carries no header.
	ContentType string
	// ReadFrom is the node that supplied Body; ConfirmedBy the second node
	// that returned the same bytes, "" when none could.
	ReadFrom    string
	ConfirmedBy string
	Confirmed   bool
}

// contentTypeFor is web3's table, applied to the key (design D4: "as web3").
func contentTypeFor(key string) string {
	return web3.ContentTypeByName(path.Base("/" + key))
}

// ScriptExpr is the big-map key hash the node's `big_maps/<id>/<expr>` route
// takes: base58check, prefix `expr`, of blake2b-256 of PACK(key). For a
// string key PACK is 05 01 <4-byte big-endian length> <bytes>. Computed
// locally, so a node is never trusted with the key's hash (design 4.2).
func ScriptExpr(key string) string {
	packed := make([]byte, 6, 6+len(key))
	packed[0], packed[1] = 0x05, 0x01
	binary.BigEndian.PutUint32(packed[2:], uint32(len(key))) //nolint:gosec // keys are capped at 1024 bytes by the parser
	packed = append(packed, key...)
	h := blake2b.Sum256(packed)
	body := append([]byte{0x0d, 0x2c, 0x40, 0x1b}, h[:]...)
	s1 := sha256.Sum256(body)
	s2 := sha256.Sum256(s1[:])
	return base58.Encode(append(body, s2[:4]...))
}

// ---- Michelson JSON ------------------------------------------------------

// node is one Micheline JSON node: a primitive application, an int, bytes or
// string literal, or a sequence.
type node struct {
	Prim   string
	Args   []node
	Annots []string
	Int    string
	Bytes  string
	Str    string
	Seq    []node
	isSeq  bool
}

func (n *node) UnmarshalJSON(b []byte) error {
	b = []byte(strings.TrimSpace(string(b)))
	if len(b) > 0 && b[0] == '[' {
		n.isSeq = true
		return json.Unmarshal(b, &n.Seq)
	}
	var o struct {
		Prim   string   `json:"prim"`
		Args   []node   `json:"args"`
		Annots []string `json:"annots"`
		Int    string   `json:"int"`
		Bytes  string   `json:"bytes"`
		String string   `json:"string"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	n.Prim, n.Args, n.Annots, n.Int, n.Bytes, n.Str = o.Prim, o.Args, o.Annots, o.Int, o.Bytes, o.String
	return nil
}

func (n node) hasAnnot(a string) bool {
	for _, x := range n.Annots {
		if x == a {
			return true
		}
	}
	return false
}

// maxWalkNodes bounds the storage walk, so a hostile script cannot make it
// run unbounded.
const maxWalkNodes = 200000

// findMetadataBigMap finds the id of the big map annotated `%metadata` by
// walking the storage TYPE and VALUE together. TZIP-16 allows the field
// anywhere in the top-level tree of nested pairs, never inside an `or`, an
// `option` or a `map`, so the walk descends through `pair` only.
//
// Both trees are right combs in either spelling: `pair a b c` is shorthand
// for `pair a (pair b c)`, and a value may be a `Pair` primitive or a bare
// sequence `{a; b; c}` (measured: the Tezos Mandala contract's storage comes
// back as nested sequences). align reconciles the two.
func findMetadataBigMap(typ, val node) (string, error) {
	w := walker{}
	if err := w.walk(typ, val, 0); err != nil {
		return "", err
	}
	switch {
	case w.err != nil:
		return "", w.err
	case len(w.ids) == 0:
		return "", fmt.Errorf("%w: the contract has no %%metadata field", ErrNotFound)
	case len(w.ids) > 1:
		return "", fmt.Errorf("%w: the contract has %d %%metadata fields", ErrNotFound, len(w.ids))
	}
	return w.ids[0], nil
}

type walker struct {
	ids   []string
	err   error
	nodes int
}

func (w *walker) walk(t, v node, depth int) error {
	w.nodes++
	if w.nodes > maxWalkNodes || depth > 512 {
		return errors.New("tezosstorage: storage is too large to walk")
	}
	if t.hasAnnot("%metadata") {
		if !isMetadataType(t) {
			w.err = fmt.Errorf("%w: %%metadata is not a (big_map string bytes)", ErrNotFound)
			return nil
		}
		if v.isSeq || v.Int == "" {
			return errors.New("tezosstorage: the %metadata big map has no id in storage")
		}
		w.ids = append(w.ids, v.Int)
		return nil
	}
	if t.Prim != "pair" {
		return nil
	}
	ts, vs, err := align(t.Args, valueList(v))
	if err != nil {
		return err
	}
	for i := range ts {
		if err := w.walk(ts[i], vs[i], depth+1); err != nil {
			return err
		}
	}
	return nil
}

func isMetadataType(t node) bool {
	return t.Prim == "big_map" && len(t.Args) == 2 && t.Args[0].Prim == "string" && t.Args[1].Prim == "bytes"
}

// valueList is the components of a pair value: a Pair primitive's arguments or
// a sequence's elements. A value that is neither is nil.
func valueList(v node) []node {
	if v.isSeq {
		return v.Seq
	}
	if v.Prim == "Pair" {
		return v.Args
	}
	return nil
}

// align matches the components of a pair type to those of its value, however
// either is nested to the right: the last type absorbs surplus values as one
// sequence, and a short value list expands its last element, which must
// itself be a pair.
func align(ts, vs []node) ([]node, []node, error) {
	if len(ts) < 2 {
		return nil, nil, errors.New("tezosstorage: a pair type with fewer than two components")
	}
	vs = append([]node(nil), vs...)
	for len(vs) < len(ts) {
		if len(vs) == 0 {
			return nil, nil, errors.New("tezosstorage: storage does not match its type")
		}
		last := valueList(vs[len(vs)-1])
		if last == nil {
			return nil, nil, errors.New("tezosstorage: storage does not match its type")
		}
		vs = append(vs[:len(vs)-1], last...)
	}
	if len(vs) > len(ts) {
		rest := node{isSeq: true, Seq: append([]node(nil), vs[len(ts)-1:]...)}
		vs = append(vs[:len(ts)-1], rest)
	}
	// A type with more than two components is shorthand for a right comb; its
	// last component is then the implicit pair of the rest, which the
	// recursion meets as an explicit pair type.
	if len(ts) > 2 {
		ts = append(append([]node(nil), ts[:1]...), node{Prim: "pair", Args: ts[1:]})
		if len(vs) > 2 {
			vs = []node{vs[0], {isSeq: true, Seq: vs[1:]}}
		}
	}
	return ts, vs, nil
}

// gzipMagic opens every gzip stream (RFC 1952).
var gzipMagic = []byte{0x1f, 0x8b}

// decode returns the work's bytes. A value opening with the gzip magic is
// gunzipped, bounded by MaxWorkBytes of output so a small stored value cannot
// expand into memory (a gzip bomb ends in ErrTooLarge). Nothing else is
// decoded: no other codec, no nested gzip. When the key carries no extension
// the content type is sniffed from the decoded bytes, since the stored value
// has no header to say what it is.
func decode(key string, stored []byte) (body []byte, encoding, contentType string, err error) {
	contentType = contentTypeFor(key)
	if !bytes.HasPrefix(stored, gzipMagic) {
		return stored, "", contentType, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(stored))
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %s", ErrBadEncoding, err.Error())
	}
	defer func() { _ = zr.Close() }()
	zr.Multistream(false)
	out, err := io.ReadAll(io.LimitReader(zr, MaxWorkBytes+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %s", ErrBadEncoding, err.Error())
	}
	if len(out) > MaxWorkBytes {
		return nil, "", "", fmt.Errorf("%w: gunzipped value is over %d bytes", ErrTooLarge, MaxWorkBytes)
	}
	if len(out) == 0 {
		return nil, "", "", fmt.Errorf("%w: empty after gunzip", ErrBadEncoding)
	}
	if path.Ext(key) == "" {
		contentType = sniff(out, contentType)
	}
	return out, "gzip", contentType, nil
}

// sniff names what an extension-less decoded value is: SVG by its root
// element, any other image, audio or video by net/http's signature table, and
// otherwise the fallback (text/html, design D4).
func sniff(b []byte, fallback string) string {
	head := b
	if len(head) > 512 {
		head = head[:512]
	}
	t := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(head), []byte("\xef\xbb\xbf")))
	if bytes.HasPrefix(t, []byte("<svg")) ||
		(bytes.HasPrefix(t, []byte("<?xml")) && bytes.Contains(b[:min(len(b), 2048)], []byte("<svg"))) {
		return "image/svg+xml"
	}
	ct := http.DetectContentType(head)
	for _, p := range []string{"image/", "audio/", "video/"} {
		if strings.HasPrefix(ct, p) {
			return ct
		}
	}
	return fallback
}
