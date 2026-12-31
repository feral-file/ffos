#!/usr/bin/env bash
# Exercise the kernel layer independently of Go, without an uplink.
set -euo pipefail
cd "$(dirname "$0")/.."
for tool in unshare nft ip jq python3; do
    command -v "$tool" >/dev/null || exit 77
done
if [[ ${1:-} != isolated ]]; then
    unshare --map-user=900 --map-group=900 --keep-caps --net true || exit 77
    exec unshare --map-user=900 --map-group=900 --keep-caps --net bash scripts/test-artwork-firewall.sh isolated "$(readlink /proc/self/ns/net)"
fi
[[ $(id -u) == 900 && $(readlink /proc/self/ns/net) != "$2" ]]
[[ -z $(ip route show) ]]
ip link set lo up
ip link add test0 type veth peer name test1
ip addr add 8.8.8.1/24 dev test0
ip link set test0 up
ip link set test1 up
ip route add default via 8.8.8.2
ipv6_enabled=0
if [[ -d /proc/sys/net/ipv6 ]]; then
    ipv6_enabled=1
    ip -6 addr add 2606:4700:1234::1/64 dev test0 nodad
    ip -6 route add default via 2606:4700:1234::2 dev test0
else
    echo "SKIP IPv6 packet checks (kernel IPv6 disabled)"
fi

# Count outgoing packets after the filter. Drop them here to suppress retries.
nft -f - <<'RULES'
table inet observer {
    chain out {
        type filter hook output priority 20; policy accept;
        ip daddr 93.184.216.34 tcp dport 443 counter drop
        ip6 daddr 2606:4700:4700::1111 tcp dport 443 counter drop
        tcp dport 443 counter drop
    }
}
RULES
# The disposable user namespace has only one UID. Map the account lookup
# to that UID, leaving the production rules and validation intact.
install_filter() {
    id() { [[ $* == "-u ff-artwork" ]] && command id -u; }
    # shellcheck source=archiso-ff1/airootfs/etc/NetworkManager/dispatcher.d/08-artwork
    source archiso-ff1/airootfs/etc/NetworkManager/dispatcher.d/08-artwork
    unset -f id
}
install_filter
install_filter
python3 - "$ipv6_enabled" <<'PY'
import errno, socket, sys
for ip in ("93.184.216.34", "2606:4700:4700::1111", "127.0.0.1", "8.8.8.2",
           "192.168.1.1", "198.18.0.1", "169.254.1.1", "::1", "fd00::1", "2606:4700:1234::2"):
    if ":" in ip and sys.argv[1] == "0":
        continue
    with socket.socket(socket.AF_INET6 if ":" in ip else socket.AF_INET) as s:
        s.setblocking(False)
        assert s.connect_ex((ip,443)) == errno.EINPROGRESS, ip
PY
nft list chain inet feral_artwork artwork
nft -j list chain inet observer out | jq -e --argjson ipv6_enabled "$ipv6_enabled" '[.nftables[].rule.expr[]? | .counter.packets // empty] == [1,$ipv6_enabled,0]'
nft -j list chain inet feral_artwork artwork | jq -e --argjson ipv6_enabled "$ipv6_enabled" '[.nftables[].rule.expr[]? | .counter.packets // empty] | add == (5 + 3 * $ipv6_enabled)'
