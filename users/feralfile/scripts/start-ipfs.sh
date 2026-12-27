#!/bin/bash
# Starts the device's IPFS node (feral-ipfs.service): Kubo, configured to find
# and check works by content address and to do nothing else.
#
# The configuration is written on every start, so the image owns it and an OTA
# changes it. The repository is a disposable cache (the lasting copies are in
# feral-controld's offline store), so one this Kubo cannot open is thrown away
# rather than migrated: a migration can need the network.
set -euo pipefail

IPFS="${FF_IPFS_BIN:-/usr/bin/ipfs}"
export IPFS_PATH="${FF_IPFS_REPO:-/home/feralfile/.cache/feral-ipfs}"
SOCKET="${FF_IPFS_SOCKET:-${RUNTIME_DIRECTORY:?}/api.sock}"

# Not Kubo's own file but the first thing it reads: a power cut that emptied it
# would stop every command below. Written here, whole, before any of them.
write_limits() {
  mkdir -p "$IPFS_PATH"
  # A home router's connection table is small. The connection manager only
  # trims after the fact (the office FF1 reached 270 against a mark of 80), so
  # the resource manager holds the hard limit.
  echo '{"System": {"Conns": 160, "ConnsOutbound": 160}}' > "$IPFS_PATH/libp2p-resource-limit-overrides.json"
}

write_limits
# `repo stat` opens the block store and the database, so a repository a power
# cut damaged is replaced here instead of failing the daemon on every start.
if ! grep -qx "$("$IPFS" version --repo 2>/dev/null)" "$IPFS_PATH/version" 2>/dev/null ||
  ! "$IPFS" --offline repo stat --size-only >/dev/null 2>&1; then
  rm -rf -- "$IPFS_PATH"
  "$IPFS" init --empty-repo >/dev/null
  write_limits
fi
rm -f -- "$SOCKET" "$IPFS_PATH/api"

# set <key> <json>
set_json() { "$IPFS" config --json "$1" "$2"; }

# Nothing listens: the API is a socket only this user can open, there is no
# gateway, and peers are dialed, never accepted.
set_json Addresses "{\"API\":[\"/unix/$SOCKET\"],\"Gateway\":[],\"Swarm\":[],\"Announce\":[],\"AppendAnnounce\":[],\"NoAnnounce\":[]}"
# Nothing is served or announced: the FF1 is not a server on a home network.
set_json Bitswap.ServerEnabled false
set_json Provide.Enabled false
set_json Swarm.RelayClient.Enabled false
set_json Swarm.RelayService.Enabled false
set_json Swarm.DisableNatPortMap true
set_json AutoNAT.ServiceMode '"disabled"'
set_json AutoTLS.Enabled false
set_json Discovery.MDNS.Enabled false
set_json Pubsub.Enabled false

# The node itself asks peers only. When none delivers, feral-controld asks a
# gateway for the blocks and gives them to the node to check (ipfs/gateway.go).
set_json HTTPRetrieval.Enabled false

# Two independent ways to learn who holds a work: the DHT, which nobody runs,
# and the public index. The lists live here; nothing is fetched at run time.
# Kubo also saves peers it has met and rejoins through them.
set_json AutoConf.Enabled false
set_json Routing.Type '"autoclient"'
set_json Routing.DelegatedRouters '["https://cid.contact/routing/v1/providers"]'
set_json Ipns.DelegatedPublishers '[]'
set_json DNS.Resolvers '{}'
set_json Bootstrap '[
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmNnooDu7bfjPFoTZYxMNLWUQJyrVwtbZg5gBMjTezGAJN",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmQCU2EcMqAqQPR2i9bChDtGNJchTbq5TbXJJ16u19uLTa",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmbLHAnMoJPWSCR5Zhtx6BHJX9KiKNN6tpvbUcqanj75Nb",
  "/dnsaddr/bootstrap.libp2p.io/p2p/QmcZf59bWwK5XFi76CZX8cbJ4BhTzzA3gU1ZjYZcYW3dwt",
  "/dnsaddr/va1.bootstrap.libp2p.io/p2p/12D3KooWKnDdG3iXw9eTFijk3EWSunZcFi54Zka4wmtqtt6rPxc8",
  "/ip4/104.131.131.82/tcp/4001/p2p/QmaCpDMGvV2BGHeYERUEnRQAwe3N8SzbUtfsmvsqQLuvuJ",
  "/ip4/104.131.131.82/udp/4001/quic-v1/p2p/QmaCpDMGvV2BGHeYERUEnRQAwe3N8SzbUtfsmvsqQLuvuJ"
]'

# Feral File's own node (prod-02, behind ipfs.feralfile.com) holds every work
# Feral File publishes. Kubo keeps a connection to it at all times and
# reconnects when it drops, so it is always among the peers asked for a work,
# whether or not the DHT lists it. Many of these works are held elsewhere only
# by Filebase and Pinata, which do not hand blocks to other nodes. Nothing it
# sends is trusted: every block is checked against its address like any other.
# Its peer ID is written in the image, so rotating that node's key needs a new
# image. The rest of the network is found as before and stays a source.
set_json Peering.Peers '[{
  "ID": "12D3KooWMVuQC4zVgqkuYeJ8dZtZjJR8ws13DKvE5kQtogAKg24Q",
  "Addrs": ["/dns4/swarm-tcp.ipfs.feralfile.com/tcp/4001", "/dns4/swarm-udp.ipfs.feralfile.com/udp/4001/quic-v1"]
}]'

# Private addresses are never dialed: a holder's address is untrusted, and one
# naming 192.168.1.1 must not aim the device at its owner's router.
set_json Swarm.AddrFilters '[
  "/ip4/0.0.0.0/ipcidr/8", "/ip4/10.0.0.0/ipcidr/8", "/ip4/100.64.0.0/ipcidr/10", "/ip4/127.0.0.0/ipcidr/8",
  "/ip4/169.254.0.0/ipcidr/16", "/ip4/172.16.0.0/ipcidr/12", "/ip4/192.0.0.0/ipcidr/24",
  "/ip4/192.0.2.0/ipcidr/24", "/ip4/192.168.0.0/ipcidr/16", "/ip4/198.18.0.0/ipcidr/15",
  "/ip4/198.51.100.0/ipcidr/24", "/ip4/203.0.113.0/ipcidr/24", "/ip4/224.0.0.0/ipcidr/4",
  "/ip4/240.0.0.0/ipcidr/4", "/ip6/::/ipcidr/3", "/ip6/::1/ipcidr/128",
  "/ip6/100::/ipcidr/64", "/ip6/2001:2::/ipcidr/48", "/ip6/2001:db8::/ipcidr/32",
  "/ip6/fc00::/ipcidr/7", "/ip6/fe80::/ipcidr/10"
]'

set_json Swarm.ConnMgr '{"Type":"basic","LowWater":40,"HighWater":80,"GracePeriod":"20s"}'
set_json Swarm.ResourceMgr '{"Enabled":true,"MaxMemory":"256MB"}'

# Kubo reports how it is used to its makers unless told not to.
set_json Plugins '{"Plugins":{"telemetry":{"Config":{"Mode":"off"}}}}'

# Kubo only: the offline store keeps what plays.
set_json Datastore.StorageMax '"5GB"'
# A block file is on the disk before it takes its name. Otherwise a power cut
# can leave an empty file under a valid hash, and Kubo, which checks a block
# when it arrives and not when it reads it back, would hand it out as art.
spec="$("$IPFS" config Datastore.Spec | sed 's/"sync": false/"sync": true/')"
grep -q '"sync": true' <<< "$spec"
set_json Datastore.Spec "$spec"

exec "$IPFS" daemon --enable-gc --migrate=false
