# IPFS works on the FF1

The FF1 reads an IPFS work by its address alone (feral-file/feral-file#3599, #3661). The address is the hash of the
content, so the device finds whoever holds it now, checks every block against the hash, keeps the result, and plays it
from disk. Peers are asked first; for the selected work, a gateway CAR hedges after 2 s if peers have not finished (and
background prefetches fall back to gateways after 20 s without a byte), with every block checked against its hash as well.

Always on. There is no setting.

```
playlist item: source = https://ipfs.io/ipfs/<cid>/…     (never changed)
      │
feral-controld ── adds ffLocalSource = https://<cid>.ipfs.invalid/…
      ├─► DeviceLocalMaterializer ── unix socket ──► feral-ipfs (Kubo)
      │        │ whole, checked work                  peer:  Feral File's node, always connected
      │        │                                      find:  DHT + public index, together
      │        ▼                                      fetch: peers first; gateway CAR hedged at 2 s (selected) / 20 s stall
      │   offline store                               check: every block against its hash
      ▼        │
   feral-display ◄──┘  waits, or plays something else, until the work is there
```

## Parts

| Part | Where | Job |
|---|---|---|
| Node | `users/feralfile/scripts/start-ipfs.sh`, `feral-ipfs.service` | Kubo, from the image's `kubo` package. Finds, fetches, checks |
| Address | `feral-controld/contentpath/ipfs.go` | Every spelling of one address becomes one device-local source |
| Reader | `feral-controld/ipfs` | What a work needs, its limits, its file types, staging on disk |
| Store | `feral-controld/offlinecache/ipfs.go` | Queue in play order, retries, the stored record |
| Player | `feral-display/src/playback.cpp`, `public_main.cpp` | Opens the local copy, waits, moves on |

## Rules that must hold

1. **The item's `source` never changes.** The app matches works by it and downloads are filed under it. The local address
   travels beside it as `ffLocalSource`. controld removes any value a sender supplies: it could name another work's files.
2. **A `.ipfs.invalid` request never reaches the network.** A file the store does not hold fails.
3. **Nothing half-read or unchecked is shown.** A work is staged whole, then published in one step.
4. **The node can die at any time.** Stored works play without it, and it has a memory limit of its own.
5. **An untrusted address cannot hurt the device.** Sizes, file counts and depth are bounded, 5 GB of disk stays free, and file
   names in the content never reach the file system.

## Behavior

**Addresses read.** `ipfs://<cid>/…`, `https://<any host>/ipfs/<cid>/…`, `https://<cid>.ipfs.<any host>/…`. The query is kept
byte for byte. Left as before: HLS and DASH playlists, which open their segments while they run.

**What is fetched.** One file for an image, video or model. The whole folder under the CID for a page, because its scripts
and images are there and nothing lists them. An SVG brings its folder only when it names another file. Limits: 4 GB for a file; 1 GB, 8,192 paths and 16 levels for a folder.

**File types.** By extension, then by the first bytes, as an IPFS gateway does it, since that is how artists saw their work served.

**Order.** Three at a time, in play order from the work the viewer selected: the one loading, or the one on screen when none
is. The selected work goes first, in a fourth slot kept for it, so reads that stall cannot hold it back (feral-file#3673). When the selection moves on, a read still in that slot gives it up and queues again. A new playlist
drops what was still queued for the old one.

**When peers are slow or silent.** Peers are always asked first. For the selected (foreground) work, if peers have not finished
after 2 s, controld hedges a gateway request over HTTPS in parallel (the one the playlist named, then `mediaHealth.ipfsGateways`,
Filebase and Pinata by default) so cold third-party works do not wait on DHT discovery or a slow-dripping peer. Background
prefetches wait 20 s without a byte before asking gateways. Some networks let out only ports 80 and 443, and some holders serve
gateways but hand no blocks to other nodes. A gateway is trusted for nothing: it is asked for a CAR, the blocks themselves, and the
node checks each against its hash and refuses the archive at the first that differs (`feral-controld/ipfs/gateway.go`). One that
serves only web pages is passed over. If no gateway helps, the peers get one more try with the full 60 s. Requests to a gateway go
through the source guard, so a playlist cannot aim one at the home network.

**The selected work is always read.** Whichever IPFS work the player waits for, controld starts its read when nothing else has: after a restart
with nothing stored, and when a dated playlist moves to a day whose work is not here yet. A cast saved by a version before this one
keeps loading its works from their gateways until it is cast again.

**A new playlist** ends the reads of the old one at once, running ones too. What they fetched stays in the node's cache.

**Failure.** A read ends after 60 s without a byte; a slow one that keeps arriving does not. It is tried again after 15 s, 1 min,
5 min, then every 30 min while the work is on the playlist, and at once when a permanent peer connects (Feral File's node, or the
node itself coming back), at most once every 5 minutes. A work the viewer selects is also tried at once, at most once every
5 minutes for that work. A work over the limits, with
nothing to open, or that does not fit the store beside the rest of its playlist, is not retried. The periodic playlist refresh leaves
failed works to this schedule; casting again starts them afresh.

**Keeping.** Records do not expire: the bytes cannot change, and reading them again could fail once the holders are gone. Space is
reclaimed by least recent play.

**On screen while waiting.** The current art stays, uncovered, and after 15 s the player goes to the next work that is ready.
A work the order reached by itself gets its turn on the next round. A work the viewer asked for, by selecting it or as the
opening work of a cast, is shown as soon as its copy lands, unless the viewer has since selected, cast or stopped something, or
set Repeat one on another work. This choice is not saved across a player restart. If the only ready work is the one on screen it
keeps the screen for as long as the wait takes, and a video that ends plays again unless Repeat is off. Only when nothing of the
cast can play for five minutes does the screen say so; the first work to arrive then starts.

**Network while playing.** On, so a page can load a library from a CDN. `onchfs://` works still run with none.

**Downloads.** A work the user downloaded keeps its own copy under its own source and plays from there.

**Health.** Media health treats these works as held by the device: there is no host to judge. `ipfs_work_fetches_total{result}` counts
reads. It carries no CID, so it does not say what anyone has on the wall.

## The node

Every setting and its reason is in `start-ipfs.sh`. In short: peers only (the node itself asks no gateway), nothing served, announced or
listened on, private addresses never dialed, network settings written in the image and never downloaded, at most 160
connections, and no usage reports to Kubo's makers.

**Feral File's node.** prod-02 (`ipfs.feralfile.com`, ff-deploy) holds every work Feral File publishes, about 74,000. Each FF1
keeps a connection to it (`Peering.Peers`) and Kubo reconnects when it drops, so it is asked for every work whether or not the
DHT lists it. It is trusted for nothing: its blocks are checked like anyone's. Many Feral File works are held elsewhere only by
Filebase and Pinata, which do not hand blocks to other nodes; without this peer they come only through a gateway. Its peer ID is
written in the image, so a new key for that node needs a new image. Its repository is a disposable cache. Peers and the index see the device's address and the CIDs it asks for, as
a gateway would; there are more of them.

## If one third party goes away

| Gone | What happens |
|---|---|
| Any gateway | Nothing, while a peer has the work. Otherwise the next gateway is asked |
| Filebase, Pinata, or any one holder | Another holder serves it, if there is one |
| The public index (`cid.contact`) | The DHT finds most works |
| The DHT | The index still names holders |
| The standard entry servers | Kubo rejoins through peers it has saved. A new device needs one that answers |
| Feral File's node | Works only it holds wait, and play once it is back. The rest come from other holders |
| Ports other than 80 and 443 | Works come through gateways |
| Every holder | It plays only if already stored |

A file whose only holder does not announce it, and is not a permanent peer, and is behind no gateway asked, cannot be found.

## Known limits

- **The first play of an uncommon or large work can take minutes.** See the measurements. From Feral File's node the office FF1
  received about 0.5 MB/s on 2026-12-21, the same as through its HTTP gateway: 73 MB took two minutes.
- **A page that loads another CID by a gateway address** still goes to that gateway, as before this change.
- **Downloading a work from the app** still captures it from the address in its source, so it needs that host to answer.
- **A list larger than the disk budget** shows the works that fit.
- The old gateway code (`uarewrite`, `mediahealth`'s IPFS gateways, the player's routing) still serves those cases. It goes when
  they do. Arweave uses part of it.

## Measured

Office FF1, 2026-12-17, Kubo 0.43.2 limited to 512 MB, 84 works (993 MB: 34 from S01:E01, 25 hic et nunc, 25 fxhash), an empty
cache each time.

| | Peers + HTTPS | Peers only | Peers + HTTPS, again |
|---|---|---|---|
| Arrived in full | 84 | 84 | 84 |
| Median | 3.1 s | 2.7 s | 3.3 s |
| 90th percentile | 25.8 s | 24.9 s | 34.3 s |
| Slowest | 203 s | 146 s | 139 s |

- Kubo used up to 357 MB and about 70% of one of 16 cores, and did not restart.
- The one animated work measured under load kept its 20 frames a second.
- HTTPS made no clear difference where peers were reachable, so the node does not use it.
- Not measured: 4K video during a fetch, a home router, other networks, and this code on a device.

## Choices

| Not this | Because |
|---|---|
| Gateways first (#601) | Still a list of hosts. They are the last resort, and are asked for blocks, not files |
| Replacing `source`, as onchfs and web3 do | Breaks matching in installed apps and loses downloads |
| A gateway inside the FF1 for the player | A stalled fetch would freeze the art mid-play |
| IPFS libraries inside controld | A peer-to-peer stack in the service that owns recovery |
