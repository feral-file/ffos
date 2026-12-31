"""Run via egress_public_route_test.sh PLAYER sandbox in the private fixture."""
import os
from pathlib import Path
import select
import shutil
import signal
import socket
import subprocess
import sys

helper = str(Path(sys.argv[1]).resolve())
bwrap = shutil.which("bwrap")
curl = shutil.which("curl")
if not bwrap or not curl:
    sys.exit(77)
sandbox = [bwrap, "--die-with-parent", "--unshare-all", "--ro-bind", "/", "/",
           "--proc", "/proc", "--dev", "/dev"]
if subprocess.run([*sandbox, "/bin/true"]).returncode:
    sys.exit(77)  # Some CI containers disable nested user namespaces.

with socket.socket() as canary:
    canary.bind(("127.0.0.1", 0))
    canary.listen()
    host = f"127.0.0.1:{canary.getsockname()[1]}"
    for scheme in ("http", "https"):
        cmd = [helper, "host", *sandbox, helper, "inside", curl, "--max-time", "4",
               "--silent", "--output", "/dev/null", "--noproxy", "", "--proxy",
               "http://127.0.0.1:17873", "--write-out", "%{http_code} %{http_connect}",
               f"{scheme}://{host}/canary"]
        child = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                 text=True, start_new_session=True)
        try:
            out, err = child.communicate(timeout=8)
        except subprocess.TimeoutExpired:
            os.killpg(child.pid, signal.SIGKILL)
            raise AssertionError("worker exit left the namespace or proxy alive")
        assert out == ("502 000" if scheme == "http" else "000 502"), (out, err)
    canary.setblocking(False)
    try:
        connection, _ = canary.accept()
    except BlockingIOError:
        print("HTTP and CONNECT denied. Host canary received zero connections. Both workers exited.")
    else:
        connection.close()
        raise AssertionError("host canary received a connection")

# The capture relay must forward only the management connection into the
# worker. Use a tiny stand-in for CEF to check inherited FDs and lifetime.
with socket.socket() as reservation:
    reservation.bind(("127.0.0.1", 0))
    port = str(reservation.getsockname()[1])
worker = r"""
import os, socket, stat, sys
for fd in os.listdir("/proc/self/fd"):
    try:
        mode = os.fstat(int(fd)).st_mode
    except OSError:
        continue
    assert not stat.S_ISSOCK(mode), "unexpected inherited control socket"
# The background worker has the proxy but cannot use it to reach host CDP.
with socket.create_connection(("127.0.0.1", 17873), timeout=3) as proxy:
    proxy.sendall(f"CONNECT 127.0.0.1:{sys.argv[1]} HTTP/1.1\r\nHost: 127.0.0.1:{sys.argv[1]}\r\n\r\n".encode())
    assert proxy.recv(64).startswith(b"HTTP/1.1 502")
with socket.socket() as listener:
    listener.bind(("127.0.0.1", int(sys.argv[1])))
    listener.listen()
    print("ready", flush=True)
    conn, _ = listener.accept()
    with conn:
        conn.sendall(conn.recv(16))
"""
for generation in range(2):
    cmd = [helper, "capture-host", port, *sandbox, helper, "capture-inside",
           sys.executable, "-c", worker, port]
    with subprocess.Popen(cmd, stdout=subprocess.PIPE, start_new_session=True) as child:
        try:
            assert select.select([child.stdout], [], [], 6)[0]
            assert child.stdout.readline() == b"ready\n"
            with socket.create_connection(("127.0.0.1", int(port)), timeout=3) as c:
                c.sendall(b"management")
                assert c.recv(16) == b"management"
            assert child.wait(timeout=5) == 0
        finally:
            if child.poll() is None:
                os.killpg(child.pid, signal.SIGKILL)
print("Capture management channel retired and rebound across replacement.")

# No direct fallback when the broker or sandbox cannot start.
for cmd in ([helper, "inside", "/bin/true"], [helper, "host", "/missing-bwrap", helper, "inside", "/bin/true"]):
    assert subprocess.run(cmd, timeout=5).returncode != 0
