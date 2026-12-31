#!/bin/bash
# A synthetic Internet route and LAN inside disposable namespaces. Neither
# endpoint has an uplink. Exercise the real route lookup, proxy and TLS client.
set -eu
helper=$(realpath "$1")
tests=$(dirname "$(realpath "$0")")
mode=${2:-route}
if [[ ${3:-} != inside ]]; then
  for tool in bwrap curl ip nsenter openssl python3 unshare mount systemd-socket-activate; do
    command -v "$tool" >/dev/null || exit 77
  done
  unshare --map-root-user --net -- /bin/true || exit 77
  exec unshare --map-root-user --net --mount --pid --fork --mount-proc bash "$0" "$helper" "$mode" inside
fi
# Never bind over the device service. The test socket and its broker live
# only in this private mount, PID and network namespace.
[[ $$ == 1 && -z $(ip route show) ]] || exit 1
if [[ ${FFOS_LIVE_FIXTURE:-0} == 1 ]]; then exec 8</run; fi
mount -t tmpfs tmpfs /run
if [[ ${FFOS_LIVE_FIXTURE:-0} == 1 ]]; then
  touch /run/seatd.sock
  mount --no-canonicalize --bind /proc/self/fd/8/seatd.sock /run/seatd.sock
  exec 8<&-
fi
ip link set lo up
systemd-socket-activate --listen=/run/feral-artwork.sock "$helper" broker &
broker=$!
for ((i=0; i<100; i++)); do [ -S /run/feral-artwork.sock ] && break; sleep .02; done
test -S /run/feral-artwork.sock
if [[ $mode == sandbox ]]; then
  python3 "$tests/egress_sandbox_test.py" "$helper"
  kill "$broker"
  wait "$broker" || true
  # A missing broker cannot turn a proxy request into direct host access.
  if "$helper" host /usr/bin/bwrap --unshare-all --ro-bind / / --dev /dev --proc /proc \
      "$helper" inside /usr/bin/curl --silent --max-time 3 --noproxy '' --proxy http://127.0.0.1:17873 http://127.0.0.1:1111; then
    exit 1
  fi
  exit 0
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
unshare --net sleep 180 &
peer=$!
for ((i=0; i<100; i++)); do
  [ "$(readlink /proc/"$peer"/ns/net)" != "$(readlink /proc/self/ns/net)" ] && break
  sleep .02
done
ip link add art-client type veth peer name art-server netns "$peer"
ip addr add 192.168.250.1/30 dev art-client
ip link set art-client up
in_peer=(nsenter -t "$peer" -n)
"${in_peer[@]}" ip addr add 192.168.250.2/30 dev art-server
"${in_peer[@]}" ip link set art-server up
# This globally numbered IP exists only on the test server's isolated loopback.
public=93.184.216.34
"${in_peer[@]}" ip link set lo up
"${in_peer[@]}" ip addr add "$public/32" dev lo
ip link set lo up
ip addr add 8.8.8.1/30 dev art-client
"${in_peer[@]}" ip addr add 8.8.8.2/30 dev art-server
"${in_peer[@]}" ip addr add 198.18.0.1/32 dev lo
ip route add default via 192.168.250.2
# Change the answer between workers while keeping the same broker process.
# Only this mount namespace sees the synthetic resolver.
echo nameserver 192.168.250.2 > resolv.conf
mount --bind resolv.conf /etc/resolv.conf
echo "$public" > answer
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=fixture \
  -addext "subjectAltName=IP:$public" -out cert.pem -keyout key.pem 2>/dev/null
echo artwork-response > canary
"${in_peer[@]}" python3 - <<'PY' &
import base64, hashlib, http.server, socket, ssl, struct, threading
from pathlib import Path

dns = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
dns.bind(("192.168.250.2", 53))
def resolve():
    while True:
        query, addr = dns.recvfrom(4096)
        # Echo a single question and omit EDNS options. Never forward queries.
        end = query.index(0, 12) + 5
        question = query[12:end]
        answer = b""
        if question == b"\x06switch\x04test\x00\x00\x01\x00\x01":
            ip = Path("answer").read_text().strip()
            with open("lookups", "a") as log:
                print(ip, file=log)
            answer = struct.pack("!HHHIH4s", 0xc00c, 1, 1, 0, 4, socket.inet_aton(ip))
        header = query[:2] + struct.pack("!HHHHH", 0x8180, 1, int(bool(answer)), 0, 0)
        dns.sendto(header + question + answer, addr)
threading.Thread(target=resolve, daemon=True).start()

class Handler(http.server.SimpleHTTPRequestHandler):
    def end_headers(self):
        if self.path == "/movie.mp4":
            self.send_header("Cache-Control", "public, max-age=600")
        super().end_headers()

    def do_GET(self):
        with open("requests", "a") as requests:
            print(self.path.split("?")[0], file=requests)
        if self.path == "/socket":
            key = self.headers["Sec-WebSocket-Key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
            self.protocol_version = "HTTP/1.1"
            self.send_response(101)
            self.send_header("Connection", "Upgrade")
            self.send_header("Upgrade", "websocket")
            self.send_header("Sec-WebSocket-Accept", base64.b64encode(hashlib.sha1(key.encode()).digest()).decode())
            self.end_headers()
            self.wfile.write(bytes([129, 2]) + b"ok")
            self.close_connection = True
            return
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", "http://192.168.250.2:18080/canary")
            self.end_headers()
            return
        super().do_GET()
class Server(http.server.ThreadingHTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        with open("connections", "a") as counts:
            print(conn.getsockname()[0], file=counts)
        return conn, addr
plain = Server(("", 18080), Handler)
class Gateway(Handler):
    def guess_type(self, path):
        if self.path.startswith("/ipfs/"):
            return "application/vnd.ipld.car"
        return super().guess_type(path)
https = Server(("", 18443), Gateway)
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.load_cert_chain("cert.pem", "key.pem")
https.socket = tls.wrap_socket(https.socket, server_side=True)
threading.Thread(target=https.serve_forever, daemon=True).start()
Path("ready").touch()
plain.serve_forever()
PY
for ((i=0; i<100; i++)); do [ -f ready ] && break; sleep .02; done
test -f ready
request() {
  "$helper" "$1" /usr/bin/bwrap --die-with-parent --unshare-all --ro-bind / / \
    --dev /dev --proc /proc "$helper" inside /usr/bin/curl --max-time 5 --silent \
    --show-error --noproxy '' --proxy http://127.0.0.1:17873 --cacert "$work/cert.pem" "${@:2}"
}
for url in "http://$public:18080/canary" "https://$public:18443/canary"; do
  test "$(request host --fail "$url")" = artwork-response
done
name=http://switch.test:18080/canary
test "$(request host --fail "$name")" = artwork-response
for answer in 192.168.250.2 198.18.0.1 8.8.8.2; do
  echo "$answer" > answer
  test "$(request host -o /dev/null -w '%{http_code}' "$name")" = 502
  grep -Fxq "$answer" lookups
done
lan=http://192.168.250.2:18080/canary
test "$(request host -o /dev/null -w '%{http_code}' "$lan")" = 502
for target in 198.18.0.1 8.8.8.2 8.8.8.1; do
  test "$(request host -o /dev/null -w '%{http_code}' "http://$target:18080/canary")" = 502
done
test "$(request host -L -o /dev/null -w '%{http_code}' "http://$public:18080/redirect")" = 502
# The next worker sees a changed FIB even for the previously accepted IP.
ip route add "$public/32" via 192.168.250.2
test "$(request host -o /dev/null -w '%{http_code}' "http://$public:18080/canary")" = 502
ip route del "$public/32"
test "$(request host --fail "http://$public:18080/canary")" = artwork-response
# No broker in offline mode. Neither a direct dial nor an explicit proxy works.
for proxy in "" http://127.0.0.1:17873; do
  if bwrap --die-with-parent --unshare-all --ro-bind / / --dev /dev --proc /proc \
      /usr/bin/curl -s --max-time 3 --noproxy "" --proxy "$proxy" "http://$public:18080/canary"; then
    echo "Offline worker reached a network endpoint" >&2
    exit 1
  fi
done
test "$(grep -cxF "$public" connections)" = 5

# Optional compiled offlinecache tests run in the same host namespace.
if [[ ${FFOS_IPFS_FIXTURE:-0} == 1 ]]; then
  # Both repositories, the API socket and daemon are private to this fixture.
  # The empty consumer cannot reach any peers. It must import the CAR via TLS.
  mkdir /run/kubo
  mount -t tmpfs -o size=6G,mode=0700 tmpfs /run/kubo
  (
    export HOME=/run/kubo IPFS_PATH=/run/kubo/producer
    ipfs init --profile=test >/dev/null
    cid=$(ipfs add --offline --cid-version=1 -Q canary)
    mkdir ipfs
    ipfs dag export "$cid" > "ipfs/$cid"
    export IPFS_PATH=/run/kubo/consumer
    ipfs init --profile=test >/dev/null
    ipfs config Addresses.API /unix/run/fixture-ipfs.sock
    ipfs daemon > /run/kubo/node.log 2>&1 &
    node=$!
    trap 'kill "$node" 2>/dev/null || true; wait "$node" || true' EXIT
    for ((i=0; i<200; i++)); do [ -S /run/fixture-ipfs.sock ] && break; sleep .05; done
    test -S /run/fixture-ipfs.sock
    TMPDIR=/run/kubo FFOS_FIXTURE_CID="$cid" FFOS_CAPTURE_FIXTURE=isolated-peer SSL_CERT_FILE="$work/cert.pem" \
      "$FFOS_OFFLINE_TEST_BIN" -test.v -test.run '^TestIsolatedIPFSGateway$'
    grep -Fxq "/ipfs/$cid" requests
  )
fi
if [[ -n ${FFOS_OFFLINE_TEST_BIN:-} ]]; then
  FFOS_CAPTURE_FIXTURE=isolated-peer \
    unshare --map-user=1000 --map-group=1000 -- \
    "$FFOS_OFFLINE_TEST_BIN" -test.v -test.run '^Test(Capturer_RealBrowser_LoopbackRequestsNeverLeaveTheBrowser|PublicArtworkFixture)$'
fi
if [[ ${FFOS_LIVE_FIXTURE:-0} == 1 ]]; then
  # The cache reserves 5 GiB. A private sparse tmpfs keeps the device cache untouched.
  mkdir /run/playback
  mount -t tmpfs -o size=6G,mode=0700 tmpfs /run/playback
  export TMPDIR=/run/playback
  unshare --map-user=1000 --map-group=1000 -- python3 -B "$tests/egress_playback_test.py" "$helper"
fi
if grep -vxF "$public" connections; then
  echo 'Unexpected artwork connection to LAN or simulated router' >&2
  exit 1
fi
echo "Public accepts: $(wc -l < connections). LAN and fake-IP accepts: 0."
