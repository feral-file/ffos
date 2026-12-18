package contentpath

import (
	"crypto/sha256"
	"encoding/base32"
	"net/url"
	"strings"

	"github.com/mr-tron/base58"
)

// tezos-storage:// is TZIP-16's URI for one entry of a contract's `%metadata`
// big map: a work whose bytes are a value the chain holds under a key, with
// nothing in the player that is particular to one artist (feral-file#3599).
//
//	tezos-storage://<KT1 address>.<network>/<key>
//
// The value is "the direct stream of bytes of the data being stored", with no
// PACK and no quoting. Like web3 there is no content address, so the trust is
// the node's (see the tezosstorage package for the pinned block and the
// second opinion).
//
// The kiosk loads http(s) only, so the work is given a device-local source
// URL that names the same entry:
//
//	https://<base32(KT1 hash, 20 bytes)>.<network>.tezos-storage.invalid/<escaped key>
//
//   - `.invalid` never resolves (RFC 6761): nothing dials it.
//   - base32 puts the 20-byte hash in one DNS label, as web3 does.
//   - the network is its lower-case alias (`mainnet`). A base58 chain id
//     (`NetXdQprcVkpaWU`) is refused: hosts are case-insensitive, so a
//     mixed-case id could not be read back, and `mainnet` already names it.
//   - the key is the path, percent-encoded in ONE canonical spelling: every
//     byte but RFC 3986's unreserved set is escaped, upper-case hex. TZIP-16
//     forbids a second "/" in the path and has it written %2F, so the key may
//     contain "/" and the path never does. One key, one source, one cache
//     key, however the URI spelled it. An empty key is "/".
//
// Refused, each by design D3 of docs/tezos-storage.md: a host-less URI
// (`tezos-storage:hello`, "this contract" — a playlist has no current
// contract), a query and a fragment (TZIP-16 gives them no meaning here), a
// tz1/tz2 address (a metadata big map belongs to a contract), a bad checksum,
// and a key holding a byte a Michelson string cannot (printable ASCII and
// newline only; the node rejects the rest, measured).
//
// ParseTezosStorage and ParseTezosStorageSourceURL are each other's inverse
// for everything the first accepts: the second refuses any path that is not
// the canonical spelling of the key it decodes to.

// TezosStorageHostSuffix ends every device-local tezos-storage source host.
const TezosStorageHostSuffix = ".tezos-storage.invalid"

// TezosStorageMainnet is the only network the device reads (design D2).
const TezosStorageMainnet = "mainnet"

// MaxTezosStorageKeyBytes bounds a key. A Michelson string has no limit of
// its own; this one only stops a hostile playlist from carrying a megabyte
// into a URL.
const MaxTezosStorageKeyBytes = 1024

var (
	tezosStorageScheme = "tezos-storage://"
	// ktPrefix is the base58check prefix that makes a 20-byte hash a KT1.
	ktPrefix = []byte{0x02, 0x5a, 0x79}
	// tezosBase32 is the same lower-case unpadded alphabet web3 uses.
	tezosBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
)

const tezosContractLabelLen = 32

// TezosStorage is one parsed tezos-storage:// reference.
type TezosStorage struct {
	// Contract is the KT1 address, base58check.
	Contract string
	// Network is the lower-case network alias. The parsers accept any alias
	// so that a work on another network reaches the reader and fails there
	// with its name (design D2) instead of silently staying unmapped.
	Network string
	// Key is the decoded key in the contract's %metadata big map.
	Key string
}

// ParseTezosStorage parses a `tezos-storage://` URI.
func ParseTezosStorage(raw string) (TezosStorage, bool) {
	if len(raw) < len(tezosStorageScheme) || !strings.EqualFold(raw[:len(tezosStorageScheme)], tezosStorageScheme) {
		return TezosStorage{}, false
	}
	rest := raw[len(tezosStorageScheme):]
	if strings.ContainsAny(rest, "?#") {
		return TezosStorage{}, false
	}
	authority, escapedKey, hasKey := strings.Cut(rest, "/")
	if !hasKey || strings.ContainsAny(authority, "@:") {
		return TezosStorage{}, false
	}
	contract, network, ok := strings.Cut(authority, ".")
	if !ok || !validTezosNetwork(network) {
		return TezosStorage{}, false
	}
	if _, ok := decodeKT1(contract); !ok {
		return TezosStorage{}, false
	}
	// A second "/" must have been written %2F (TZIP-16); a backslash is read
	// by a browser as a slash.
	if strings.ContainsAny(escapedKey, `/\`) {
		return TezosStorage{}, false
	}
	key, err := url.PathUnescape(escapedKey)
	if err != nil || !validTezosKey(key) {
		return TezosStorage{}, false
	}
	return TezosStorage{Contract: contract, Network: network, Key: key}, true
}

// validTezosNetwork accepts a lower-case DNS-label alias ("mainnet",
// "ghostnet"). A chain id is mixed case and so never matches.
func validTezosNetwork(n string) bool {
	if n == "" || len(n) > 30 || n[0] == '-' || n[len(n)-1] == '-' {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// validTezosKey reports whether key can be a Michelson string.
func validTezosKey(key string) bool {
	// "." and ".." are dot segments: a browser collapses them before it
	// asks, so replay would never see the URL the work is stored under.
	if len(key) > MaxTezosStorageKeyBytes || key == "." || key == ".." {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c != '\n' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

// escapeTezosKey is the one canonical spelling of a key in a path.
func escapeTezosKey(key string) string {
	const upper = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upper[c>>4])
		b.WriteByte(upper[c&15])
	}
	return b.String()
}

// EscapedKey is the key as the source URL's path carries it, without the
// leading "/".
func (t TezosStorage) EscapedKey() string { return escapeTezosKey(t.Key) }

// URI is the canonical `tezos-storage://` form.
func (t TezosStorage) URI() string {
	return tezosStorageScheme + t.Contract + "." + t.Network + "/" + t.EscapedKey()
}

// Host is the device-local host of t's contract and network.
func (t TezosStorage) Host() string {
	hash, _ := decodeKT1(t.Contract)
	return tezosBase32.EncodeToString(hash) + "." + t.Network + TezosStorageHostSuffix
}

// Origin is the work's origin on the device, "https://<host>".
func (t TezosStorage) Origin() string { return "https://" + t.Host() }

// SourceURL is the device-local https URL the kiosk loads for t.
func (t TezosStorage) SourceURL() string { return t.Origin() + "/" + t.EscapedKey() }

// ParseTezosStorageSourceURL is SourceURL's inverse: only the exact shape
// SourceURL builds (https, no userinfo, port, query or fragment, a
// 32-character base32 label, a network alias, the suffix, the canonical key).
func ParseTezosStorageSourceURL(raw string) (TezosStorage, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return TezosStorage{}, false
	}
	t, ok := ParseTezosStorageHost(u.Host)
	if !ok {
		return TezosStorage{}, false
	}
	escaped := u.EscapedPath()
	if !strings.HasPrefix(escaped, "/") {
		return TezosStorage{}, false
	}
	escaped = escaped[1:]
	key, err := url.PathUnescape(escaped)
	if err != nil || !validTezosKey(key) || escapeTezosKey(key) != escaped {
		return TezosStorage{}, false
	}
	t.Key = key
	return t, true
}

// ParseTezosStorageHost parses a device-local tezos-storage host. Key is "".
func ParseTezosStorageHost(host string) (TezosStorage, bool) {
	labels, ok := strings.CutSuffix(strings.ToLower(host), TezosStorageHostSuffix)
	if !ok {
		return TezosStorage{}, false
	}
	label, network, ok := strings.Cut(labels, ".")
	if !ok || len(label) != tezosContractLabelLen || !validTezosNetwork(network) {
		return TezosStorage{}, false
	}
	hash, err := tezosBase32.DecodeString(label)
	if err != nil || len(hash) != 20 || tezosBase32.EncodeToString(hash) != label {
		return TezosStorage{}, false
	}
	return TezosStorage{Contract: encodeKT1(hash), Network: network}, true
}

// IsTezosStorageSourceURL reports whether raw is a device-local
// tezos-storage source URL.
func IsTezosStorageSourceURL(raw string) bool {
	_, ok := ParseTezosStorageSourceURL(raw)
	return ok
}

// decodeKT1 returns the 20-byte hash of a KT1 address, checksum verified.
func decodeKT1(addr string) ([]byte, bool) {
	raw, err := base58.Decode(addr)
	if err != nil || len(raw) != len(ktPrefix)+20+4 || string(raw[:3]) != string(ktPrefix) {
		return nil, false
	}
	body, sum := raw[:len(raw)-4], raw[len(raw)-4:]
	if string(checksum4(body)) != string(sum) {
		return nil, false
	}
	return raw[3 : 3+20], true
}

func encodeKT1(hash []byte) string {
	body := append(append([]byte(nil), ktPrefix...), hash...)
	return base58.Encode(append(body, checksum4(body)...))
}

func checksum4(b []byte) []byte {
	h1 := sha256.Sum256(b)
	h2 := sha256.Sum256(h1[:])
	return h2[:4]
}
