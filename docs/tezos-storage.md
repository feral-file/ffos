# `tezos-storage:` — device-local scheme (feral-file#3599)

Status: **implemented** in `components/feral-controld/tezosstorage`, with the
wiring in `contentpath`, `dp1`, `offlinecache`, `config` and `main.go`. It is
the fourth device-local scheme after onchfs, web3 and (draft) ar, and follows
the same seam (`contentpath/devicelocal.go`). The design below was written
2026-12-16 against `ffos-user` `94a05427`, parked, and unparked by the owner
on 2026-12-18; sections 1-8 are the design, **amended where the code or a
measurement showed it wrong** — the list that follows is the whole of it.

## Amendments to the design (what the implementation found)

1. **Repository.** `ffos-user` was merged into `feral-file/ffos`; the work
   lands there. Go module paths keep the name `github.com/feral-file/ffos-user/...`.
2. **Network in the host (§1, D2, §5).** The parsers accept any lower-case
   network alias (`ghostnet`) and the reader refuses it with `ErrUnsupported`
   naming the network, so a work on another network fails visibly instead of
   staying an unmapped source. A base58 chain id (`NetXdQprcVkpaWU`) is
   **refused by the parser**: a host is case-insensitive, so a mixed-case id
   cannot be read back, and `mainnet` already names that chain.
3. **Keys (§1, §5).** The key is carried in the path in ONE canonical
   spelling (only RFC 3986 unreserved bytes literal, every other byte `%XX`
   upper-case), not "as written", so two spellings of one key are one work and
   one cache key, and the kiosk requests exactly the stored URL. Refused: a
   key a Michelson string cannot hold (the node answers "a printable ascii
   string" for `é`, measured; a newline is legal), the dot segments `.` and
   `..` (a browser collapses them before replay can match), a key over 1024
   bytes.
4. **Absent key (§4.3, "unmeasured").** Measured on `rpc.tzkt.io/mainnet`,
   `rpc.tzbeta.net` and `prod.tcinfra.net/rpc/mainnet`: a present key is
   `200 {"bytes":"<hex>"}`, an absent key is `404` with an empty body.
   `ErrNotFound` is keyed on that 404 **only after the same node served the
   contract's script at the same block** — a lagging node also answers 404
   (measured: a future level), and that must never read as "absent".
5. **Script and contract errors.** Any non-200 on the script is a node
   failure, never `ErrNotFound`: a missing block, a missing contract and a
   tz1 address all answer 404, indistinguishable. A KT1 that does not exist
   therefore ends as "every endpoint failed", not "not found".
6. **Storage walk (§4.1).** Measured: the storage value comes back as nested
   **sequences** (`[a, b, c, d]`) and as `Pair` primitives mixed in one tree,
   against a type that is a binary right comb. The walk aligns the two in
   step (`align`) and is fixture-tested on two recorded mainnet storages.
7. **Second opinion (§3).** The second node is asked the whole question, the
   script and the value, at the same block, not only the value: the big map id
   comes from the script, and a node must not be able to steer the first read
   to a map the second never checked. A second node that answers "absent", "no
   metadata" or "too large" where the first returned bytes is `ErrDisagree`
   (it answered at that block); unreachable, behind or malformed is no
   opinion. **The same holds when the first answer is negative** (review
   round 1): "absent", "no metadata" or "too large" from the first node is
   confirmed by the next reachable node before it stands; the same kind of
   answer stands, bytes or another kind is `ErrDisagree`, no opinion leaves
   the first node's answer as it is. One node can therefore never turn an
   existing work into "not found" while another reachable node holds it. The
   guarantee is fail-closed: a single dishonest reachable node can make a read
   fail with `ErrDisagree`, it cannot make the device show different bytes or
   a false absence.
8. **Nodes (§4, §6).** `DefaultEndpoints` is `mainnet.smartpy.io`,
   `rpc.tzkt.io/mainnet` (both already used by onchfs) and `rpc.tzbeta.net`
   (answered the same bytes for the same key on 2026-12-18). The owner's
   principle "no gateway written in FF OS" is **not met for chain reads**:
   like web3's list, this is a list of public nodes written into the device.
9. **Real works are gzip (owner's call, decided 2026-12-18): amends D1.** Both
   measured collections — Tezos Mandala (`KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H`,
   key `001`, 843 bytes `1f8b…`) and `KT1EH8yKXkRoxNkULRB1dSuwhkKyi5LJH82o`
   (key `0DB`, 825 bytes `1f8b…`) — store **gzip** values with no key
   extension, so as delivered they displayed as noise. The reader now detects
   the gzip magic bytes (`1f 8b`) and serves the decompressed value. Kept
   narrow:
   - **gzip only.** No other codec, no nested gzip, only the first gzip member
     is read; a value that does not open with the magic is untouched.
   - **Bounded.** Output is capped at `MaxWorkBytes` (1 MiB) while it is being
     read, so a small stored value cannot expand into memory; over the cap is
     `ErrTooLarge` (a gzip bomb ends there). A value with the magic that does
     not decode, or decodes to nothing, is `ErrBadEncoding`, never served raw.
   - **The second node is compared on the stored bytes**, before decoding, so
     the consensus check is about what the chain holds.
   - **Content type.** A key with an extension keeps web3's table (D4). A key
     with no extension is sniffed from the decoded bytes: SVG by its root
     element, otherwise an image/audio/video signature, otherwise `text/html`.
     Without this the decoded SVG would be served as `text/html`.
   - Verified on mainnet: `001` decodes to a 4,767-byte `image/svg+xml`
     (block 16291906, smartpy, confirmed by tzkt); `0DB` to a 4,392-byte
     `image/svg+xml`. Their `contents` key (the TZIP-16 JSON document) is plain
     and unchanged.

## 1. What the scheme is

TZIP-16 (Contract Metadata, status Final) gives a Tezos contract a
`(big_map %metadata string bytes)` field and a URI scheme that names one entry
of it:

```
tezos-storage://<KT1 address>.<network>/<key>
```

- Host: `<address>.<network>`; the network is `mainnet`, another public alias,
  or a base58 chain id (`NetXdQprcVkpaWU`).
- Path: the key in `%metadata`. Only the **first** `/` is removed; any other
  `/` is forbidden and must be written `%2F`.
- The value is "the direct stream of bytes of the data being stored", with no
  `PACK` and no quoting.
- Host-less forms (`tezos-storage:hello`) mean "this contract, this network",
  which only has a meaning inside a contract's own metadata.

The issue calls it "the Tezos form of the same idea" as `web3://`: the work is
bytes the chain returns for an address, with nothing particular to one artist in
the player. The player holds no key name and no contract.

## 2. Decisions this design asks for

These are the places the spec is silent or a player must choose. Each is
written as a decision, with what it costs.

| # | Decision | Why |
|---|---|---|
| D1 | **A value is the work, served as delivered.** If the bytes happen to be a URI (`ipfs://…`, `sha256://…`, another `tezos-storage:`), they are still the bytes. No indirection is followed. | TZIP-16's own use of the empty key is "a URI to a JSON document", so a player that followed values would be resolving metadata, not a work. Following one hop would also mean resolving a scheme named by a value the playlist author never signed. |
| D2 | **Only `mainnet` is read.** Another alias or a `Net…` id is refused with `ErrUnsupported`, naming the network. | Same rule as web3's `DefaultEndpoints`: no public node is listed for a network no work has been read through. A testnet work on a fielded device is a mistake, not a feature. |
| D3 | **Host-less URIs, a query and a fragment are refused.** | A playlist has no "current contract". TZIP-16 defines no meaning for `?` or `#` on this scheme, and web3's reason for carrying them (a generative seed) does not apply to a key lookup. A source carrying one is refused rather than rewritten into a source nothing recognizes. |
| D4 | **Content type comes from the key's extension, default `text/html`**, through the same table web3 uses (`web3.mimeByExt`). | A big-map value carries no header. Same trade-off web3 states: the URL decides, the bytes never do. The cost is that an extension-less key holding an image is served as HTML. The alternative (pass the manifest's `medium.type` down to the materializer) is wider than this scheme and should be its own change. **Owner's call (2026-12-16): "như web3".** |
| D5 | **`MaxWorkBytes` is 1 MiB, not web3's 16 MiB.** | A Tezos operation is capped near 32 KiB, so one big-map value is small (onchfs chunks its files for this reason). A bound this far above the real maximum only exists to stop a hostile node. |
| D6 | **No new `Depends on` edge to another repo.** | The scheme is TZIP-16, which binds a DP-1 player (the issue's own table). Nothing here asks ff-indexer-v2, the catalog or the app to publish anything. |

## 3. Trust

A big-map value has no content address. Like web3 and unlike `ipfs://`,
`ar://` and `onchfs://`, the bytes cannot prove themselves: the guarantee is the
chain's consensus, reached through a node. The device therefore does what the
web3 reader does and no more:

1. **Pin one block.** Every call of one read is made at one block, taken
   `pinDepth` (3) below the median of the heads the nodes report, so no single
   node picks it. On Tezos this is also stronger than on EVM: a Tenderbake block
   with blocks built on top of it is final, so a block three deep will not be
   reorganized. *(Stated from the Octez documentation, not measured here.)*
2. **Second opinion.** After one node answers — with bytes, or with "absent",
   "no metadata", "too large" — the next node is asked the same question at the
   same block. A different answer fails the read with `ErrDisagree`; a second
   node that is unreachable or behind is not a failure.
3. **The residual risk is stated, not hidden:** one reachable node that lies
   while every other is unreachable.

No verifier is claimed that does not exist. The issue's table says "trusted
through a node" for this row, and so does this design.

## 4. How a read works

Each step was run against a public node (`mainnet.smartpy.io`, 2026-12-16)
unless it says otherwise.

```
resolve(KT1, key):
  head   = GET  /chains/main/blocks/head/header            -> chain_id, level
           chain_id must be NetXdQprcVkpaWU (mainnet), else wrong-chain, next node
  block  = max(level - 3, 0)                                (median-pinned, see §3)
  script = GET  /chains/main/blocks/<block>/context/contracts/<KT1>/script
  id     = the int in storage at the %metadata field, found by walking the
           storage *type* and the storage *value* together (§4.1)
           type must be (big_map string bytes), else "no TZIP-16 metadata"
  expr   = script_expr(PACK(key))                           (§4.2, computed locally)
  value  = GET  /chains/main/blocks/<block>/context/big_maps/<id>/<expr>
           -> {"bytes": "<hex>"}                            (measured: key "" of one big map
              of fxhash's gentk contract returned an ipfs:// URI; that this
              map is its %metadata was not confirmed, only its shape fits)
```

### 4.1 Finding the big map

TZIP-16 allows `%metadata` anywhere in the top-level tree of nested pairs, but
not inside an `or`, an `option` or a `map`. The storage *type* in `script` names
the field by annotation; the storage *value* holds the big-map id at the same
position. Both are Michelson trees where `pair a b c` is shorthand for
`pair a (pair b c)`, and the Optimized unparsing mode used throughout the onchfs
reader returns the n-ary form (measured: a three-argument `Pair` in a real
storage). The walk therefore has to flatten right combs on both sides in step.
This is the fiddly part of the scheme and gets recorded fixtures like onchfs's
`testdata/`.

The script is the whole contract code, so its answer is the largest the node
returns. Cap the body like `maxRPCBody`, and read the script once per read, not
once per key.

**Why not the shortcut.** `POST …/context/contracts/<KT1>/big_map_get` exists
on the node, but it answered `null` in every probe (two nodes, three contracts).
Whether those keys existed was not confirmed, so this proves nothing about the
call; it only means the one route measured to return a value,
`big_maps/<id>/<expr>`, is the one used. Re-test `big_map_get` against a contract
whose `%metadata` is known before choosing it over the two-step read.

### 4.2 The key

`script_expr` is `blake2b-256` of the packed key, base58check-encoded with the
`expr` prefix `0x0d2c401b`. For a string key, `PACK` is `05 01 <4-byte big-endian
length> <UTF-8>`. Checked against the node: the node's `pack_data` for `""`
returns `050100000000`, and hashing that locally gave the expression whose
lookup returned the real value. Computed locally, so a read costs no
`pack_data` round trip and a node cannot be trusted with the key's hash.
`golang.org/x/crypto/blake2b` is already in the module via `x/crypto`;
base58check is about 20 lines of stdlib.

### 4.3 Errors

Mapped as web3 maps them, so the materializer and the kiosk path need no new
case:

| Outcome | Error | Another node tried? |
|---|---|---|
| contract has no `%metadata`, or it is not `(big_map string bytes)` | `ErrNotFound` | no |
| key absent from the map | `ErrNotFound` | no |
| value larger than `MaxWorkBytes` | `ErrTooLarge` | no |
| two nodes return different bytes | `ErrDisagree` | no |
| network other than mainnet | `ErrUnsupported` | no |
| wrong chain, HTTP error, malformed answer, timeout | node failure | yes, and the node is cooled for a minute |

**Unmeasured:** what a node answers for an *absent* key (a 404 with a service
error is expected, not seen). The implementation must record it as a fixture
before `ErrNotFound` is keyed on a status or a body.

## 5. The device-local source

Same shape as web3, so every scheme-agnostic caller treats it identically:

```
https://<base32(contract, 20 bytes)>.mainnet.tezos-storage.invalid/<escaped key>
```

- `.invalid` never resolves (RFC 6761); nothing dials it.
- A `KT1` address is base58check of a 20-byte hash with prefix `0x025a79`;
  base32 puts it in one DNS label (32 characters).
- The network label is the alias `mainnet`, never the `Net…` id: hosts are
  case-insensitive and a base58 id is not.
- The key is carried in the path **as written**, with its percent-encoding, and
  an empty key is `/`. `ParseTezosStorage` and `ParseTezosStorageSourceURL` are
  each other's inverse for everything the first accepts, and that is checked,
  not reasoned about (the `roundTrips` rule of `contentpath/web3.go`).
- One origin per contract, as web3 has, so two keys of one contract share
  `localStorage`. Stated cost, same as web3.

## 6. Where the code goes

A new package, `components/feral-controld/tezosstorage`, beside `web3` and
`onchfs`. It has its own small Tezos client (head, chain check, two GETs) rather
than importing `onchfs`, as `web3/rpc.go` already keeps its own wire.

- **Cost of that choice:** the Tezos node list and the head/pin logic then exist
  in two packages. Same hazard as the DRM predicate's three copies, same remedy:
  a comment on each and a test that pins the endpoint lists equal.
- **The alternative** is extracting a `tezosrpc` package both use. It is cleaner
  and it edits `onchfs`, which is shipped and verified inode by inode. Not worth
  it for a third caller; revisit at the fourth.

The wiring is the five-place list `contentpath/devicelocal.go` already
publishes, which this design does not extend:

1. `contentpath/devicelocal.go`: `SchemeTezosStorage` and its case in
   `DeviceLocalSourceScheme`.
2. `contentpath/tezosstorage.go`: the parser and its `SourceURL` /
   `ParseTezosStorageSourceURL` inverse pair.
3. `deviceLocalSchemes` in the same file (a test pins the list against the
   switch).
4. `offlinecache.DeviceLocalMaterializer.resources`: the resolver call, plus a
   `TezosStorage` field on `DeviceLocalMaterializerConfig` and the block in
   `main.go` that builds it, mirroring the web3 block (a typed-nil guard
   included).
5. `dp1/devicelocal.go`: `deviceLocalItemSource` and the three raw-URI helpers
   `DeviceLocalSource`, `DeviceLocalSourceVariants`, `SameDeviceLocalWork`.

Config: a `tezosStorage` block with `disabled`, `chains` (node overrides, only
`mainnet`) and `requestTimeoutSeconds`, decoded by a `TezosStorageTuning` with
the same salvage-not-reject rule as `Web3Tuning`. A bad entry must never take
the daemon down (`Restart=always`).

Docs to amend in the same change (amendment duty): `AGENTS.md` of
`feral-controld` (the `contentpath` and device-local paragraphs) and this file
becomes `docs/tezos-storage.md` as the reference, as `docs/onchfs.md` is for
onchfs.

## 7. Release rail

`components/**` only, but everything on a device arrives in a full image built
by this repository (`AGENTS.md`, "Release guardrail: one shipping path"): there
is no package-only release, and the frozen package repo is never written to. So
the feature ships by an image build that carries the matching `feral-controld`
and `feral-display` packages together (the display needs the
`.tezos-storage.invalid` suffix as much as controld needs the scheme). Nothing
under `users/**` changes: the scheme adds no unit, script or port (the
materializer's loopback server is already there for the two existing schemes).
The image dispatch is the release operator's step, with its `RELEASES.md` entry
written then.

## 8. Tests the implementation starts from

Table-driven, with recorded node answers under `testdata/` as onchfs does, and a
fake node for everything else (no test dials a public node).

- **Parser:** every form in §1, including `%2F`, the empty key, an uppercase and
  a lowercase host, a bad `KT1` checksum, `tz1`/`tz2` (refused: a metadata
  big map belongs to a contract), each refused form of D2 and D3, and the
  round-trip property over generated keys.
- **Storage walk:** `%metadata` at the top, in a left branch, in a deeper comb;
  the same annotation inside an `or`, an `option` and a `map` (must be refused);
  a field named `%metadata` of the wrong type; a storage with no such field.
- **Key hash:** the vector measured above (`""` →
  `expru5X1yxJG6ezR2uHMotwMLNmSzQyh5t1vUnhjx4cS6Pv9qE1Sdo`), plus a non-ASCII key
  and a 255-byte key against `pack_data` output.
- **Trust:** two honest nodes agree; two disagree (`ErrDisagree`); the second is
  unreachable (works, unconfirmed); a node on the wrong chain is skipped; a
  lying node cannot set the pin.
- **Bounds:** an oversized value and an oversized script both refuse before they
  allocate.

## 9. What is not known

- **Whether any Feral File work uses this scheme.** Not found. What exists on
  Tezos mainnet (tzkt, 2026-12-16, `metadata.artifactUri.as=tezos-storage*`) is
  **551 tokens whose `artifactUri` is `tezos-storage:<key>`: 544 of them from
  one collection, Tezos Mandala (`KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H`)**, the
  rest scattered over five contracts with one or two tokens each. None was
  matched to a Feral File playlist or to the indexer. Two things the sample
  shows, both against this design as written:
  1. **The URI is host-less** (`tezos-storage:001`): "this token's own
     contract", which TZIP-16 allows and which D3 refuses. A player handed only
     that string cannot read it. Whoever builds the playlist `source` from the
     token (the indexer or the catalog, not the player) must write the
     contract in, `tezos-storage://KT1…mainnet/001`; that is a deliverable of
     that repo and a `Depends on` edge, not something the device may infer.
  2. **The value is not the work, it is gzip of the work.** Key `001` is 843
     bytes starting `1f8b`; decompressed it is a 4,767-byte `<svg>`. TZIP-16 says
     the value is the direct bytes; nothing in the token's metadata (no
     `formats`, no mime type) says gzip. Serving the bytes as delivered, as D1
     says, hands the kiosk gzip as `text/html`, and the key has no extension, so
     D4 serves even the decompressed SVG as `text/html`. Decompressing would be
     the player learning one collection's convention, the failure the issue
     describes ("a player that needs to know a function name has already
     failed"). Decided later by the owner: decode gzip by its magic bytes
     (amendment 9).
- **What an absent key returns** from a node (§4.3).
- **Whether `dp1-go` v0.10.0 and the DP-1 schema accept a `tezos-storage:`
  `source`.** `PlaylistItem.Source` is a plain string in dp1-go; the schema's
  own constraint on it was not read.
- **Node availability.** Only `mainnet.smartpy.io` and `rpc.tzkt.io/mainnet` are
  used by onchfs today and both answered here. Neither was checked for
  `context/contracts/<KT1>/script` size limits or rate limits on a large
  contract.
