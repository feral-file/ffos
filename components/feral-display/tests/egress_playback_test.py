"""Optional hardware leg of egress_public_route_test.sh, inside its no-uplink fixture."""
import base64
from contextlib import contextmanager
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time

tests = Path(__file__).resolve().parent
links = json.loads(subprocess.check_output(["ip", "-j", "link", "show", "up"]))
if {link["ifname"] for link in links} != {"lo", "art-client"} or not Path("ready").exists():
    raise SystemExit("requires the isolated routing fixture")
if not Path("connections").exists() or not Path("canary").exists():
    raise SystemExit("missing fixture")
origin = "http://93.184.216.34:18080/"
Path("public.svg").write_text('<svg xmlns="http://www.w3.org/2000/svg" width="2" height="2"/>')
for name in ("heartbeat", "image-ok", "ws-ok"):
    Path(name).write_text("ok")
Path("first.html").write_text("<body style='background:blue'>first<script>fetch('/optional-api')</script></body>")
Path("second.html").write_text("""<body style="background:green">second<script>
setTimeout(() => {
  const img = new Image();
  img.onload = () => fetch('/image-ok');
  img.src = '/public.svg';
  new WebSocket('ws://' + location.host + '/socket').onmessage = e => {
    if (e.data === 'ok') fetch('/ws-ok');
  };
  fetch('/redirect');
  new WebSocket('ws://192.168.250.2:18080/socket');
  fetch('http://198.18.0.1:18080/blocked', {mode:'no-cors'});
  fetch('http://127.0.0.1:18081/blocked', {mode:'no-cors'});
  setInterval(() => fetch('/heartbeat?' + Date.now()), 400);
}, 500);
</script></body>""")
shutil.copyfile(tests / "media-h264-aac.mp4", "movie.mp4")


def call(method, params=None):
    # Each command uses a new connection. No sender stays connected.
    result = subprocess.check_output([sys.executable, "-B", tests.parent / "tools/playerctl.py",
                                      "--socket", channel, method, json.dumps(params or {})], timeout=7)
    return json.loads(result)


def wait_for(predicate):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        state = call("state.get")
        if predicate(state):
            return state
        time.sleep(.2)
    raise AssertionError("presentation deadline exceeded")


def requests(path):
    return Path("requests").read_text().splitlines().count(path)


@contextmanager
def running_player():
    with subprocess.Popen([sys.argv[1], "--state-dir=" + home, "--socket=" + str(channel),
                           "--renderer-dir=/usr/share/feral-display/renderers"], env=env) as player:
        try:
            for _ in range(150):
                if channel.exists() or player.poll() is not None:
                    break
                time.sleep(.1)
            if player.poll() is not None:
                raise RuntimeError("player exited before accepting commands")
            yield
        finally:
            player.terminate()
            try:
                player.wait(timeout=5)
            except subprocess.TimeoutExpired:
                player.kill()


with tempfile.TemporaryDirectory() as home, socket.socket() as host:
    host.bind(("127.0.0.1", 18081))
    host.listen()
    host.setblocking(False)
    channel = Path(home) / "player.sock"
    env = dict(os.environ, HOME=home, XDG_CACHE_HOME=home + "/.cache")
    if os.getenv("FFOS_OFFLINE_TEST_BIN"):
        shutil.copyfile("movie.mp4", "download.mp4")
        subprocess.run([env["FFOS_OFFLINE_TEST_BIN"], "-test.v", "-test.run", "^TestDownloadForOfflinePlayback$"],
                       env=dict(env, FFOS_CAPTURE_FIXTURE="isolated-peer"), check=True, timeout=25)
        assert requests("/download.mp4") == 1
        Path("download.mp4").unlink()
    with running_player():
        call("connectivity.set", {"online": True})
        call("playback.replace", {"playlist": {"items": [
            {"source": origin + "first.html", "duration": 10},
            {"source": origin + "second.html", "duration": 0}]}})
        wait_for(lambda s: s["renderer"] == "presented" and s["selected"]["index"] == 0)
        observed = wait_for(lambda s: s.get("liveObserved"))["liveObserved"]
        assert not observed.get("incomplete"), observed
        statuses = {r["url"]: r["status"] for r in observed["resources"]}
        assert statuses[origin + "first.html"] == 200 and statuses[origin + "optional-api"] == 404
        time.sleep(10)
        wait_for(lambda s: s["renderer"] == "presented" and s["selected"]["index"] == 1
                 and requests("/image-ok") and requests("/ws-ok") and requests("/heartbeat") >= 2)
        call("playback.sleep", {"sleeping": True})
        before = requests("/ws-ok")
        call("playback.sleep", {"sleeping": False})
        wait_for(lambda s: s["renderer"] == "presented" and requests("/ws-ok") > before)
    before = requests("/ws-ok")
    with running_player():
        call("connectivity.set", {"online": True})
        wait_for(lambda s: s["renderer"] == "presented" and s["selected"]["index"] == 1
                 and requests("/ws-ok") > before)
        call("playback.replace", {"playlist": {"items": [
            {"source": origin + "movie.mp4", "duration": 0, "display": {"loop": True}}]}})
        wait_for(lambda s: s["renderer"] == "presented"
                 and (s["media"] or {}).get("importedFrames", 0) > 0)
        time.sleep(2)
        before = requests("/heartbeat")
        time.sleep(2)
        assert before == requests("/heartbeat"), "replaced artwork still running"
        assert requests("/movie.mp4") > 0
        assert any(p.is_file() and p.name != ".partial" and p.read_bytes() == Path("movie.mp4").read_bytes()
                   for p in Path(home).rglob("media/*")), "missing completed cache fill"
        call("connectivity.set", {"online": False, "sources": {"bundleRoot": home + "/.cache/offline-artworks"}})
        baseline = Path("connections").read_bytes()
        html = f"<body>offline<script>fetch('{origin}heartbeat')</script></body>"
        source = "data:text/html;base64," + base64.b64encode(html.encode()).decode()
        call("playback.replace", {"playlist": {"items": [{"source": source, "duration": 0}]}})
        wait_for(lambda s: s["renderer"] == "presented" and (s["media"] or {}).get("offline"))
        time.sleep(2)
        assert Path("connections").read_bytes() == baseline, "offline traffic"
    with running_player():
        call("connectivity.set", {"online": False, "sources": {"bundleRoot": home + "/.cache/offline-artworks"}})
        wait_for(lambda s: s["renderer"] == "presented" and (s["media"] or {}).get("offline"))
        call("playback.sleep", {"sleeping": True})
        call("playback.sleep", {"sleeping": False})
        wait_for(lambda s: s["renderer"] == "presented" and (s["media"] or {}).get("offline"))
        time.sleep(2)
        assert Path("connections").read_bytes() == baseline, "offline restart traffic"
        if os.getenv("FFOS_OFFLINE_TEST_BIN"):
            call("playback.replace", {"playlist": {"items": [
                {"source": origin + "download.mp4", "duration": 0, "display": {"loop": True}}]}})
            wait_for(lambda s: s["renderer"] == "presented"
                     and (s["media"] or {}).get("importedFrames", 0) > 0)
            time.sleep(2)
            assert Path("connections").read_bytes() == baseline, "downloaded playback made a connection"
            print("Downloaded MP4 presented offline with zero new accepts")
        # Use only the temporary player socket for controld's opt-in hardware tests.
        if os.getenv("FFOS_CONTROL_TEST_BIN"):
            control_env = dict(env, FF_NATIVE_CONTROLS_TEST_SOCKET=str(channel),
                               FF_NATIVE_STATUS_TEST_SOCKET=str(channel), FF_NATIVE_INPUT_TEST_SOCKET=str(channel))

            def device_test(binary, names):
                subprocess.run([control_env[binary], "-test.v", "-test.run", f"^TestNative({names})Device$"],
                               env=control_env, check=True, timeout=35)

            if os.getenv("FFOS_INPUT_TEST_BIN"):
                call("playback.replace", {"playlist": {"id": "controld-input-test", "items": [
                    {"source": source, "duration": 0}]}})
                wait_for(lambda s: s["renderer"] == "presented" and (s["media"] or {}).get("offline"))
                device_test("FFOS_INPUT_TEST_BIN", "Input")
            call("playback.replace", {"playlist": {"id": "controld-controls-test", "items": [
                {"source": source, "duration": 0}, {"source": source, "duration": 0}]}})
            wait_for(lambda s: s["renderer"] == "presented" and s["selected"]["index"] == 0)
            device_test("FFOS_CONTROL_TEST_BIN", "Status|History|Controls")
            call("playback.replace", {"playlist": {"id": "controld-refresh-test", "items": [
                {"source": origin + "missing.mp4", "duration": 0}]}})
            wait_for(lambda s: (s["recovery"] or {}).get("exhausted"))
            device_test("FFOS_CONTROL_TEST_BIN", "RefreshFailed")
            assert Path("connections").read_bytes() == baseline, "offline control or cache miss dialed out"
        try:
            host.accept()
        except BlockingIOError:
            print("Delayed CEF work rendered, libmpv imported frames, heartbeats stopped, host accepts 0")
        else:
            raise AssertionError("host listener reached")
