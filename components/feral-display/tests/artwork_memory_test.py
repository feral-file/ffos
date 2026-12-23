"""Exercise the diagnostic against a synthetic procfs, including a bwrap subtree."""
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest

BINARY = sys.argv.pop(1)


class ArtworkMemory(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.proc = Path(temp.name)
        self.process(10, 1, 500, "20 40")
        self.process(20, 10, 12, "")
        self.process(30, 20, 123, "")
        self.process(40, 10, 800, "")
        # CEF may launch descendants from a non-leader thread.
        thread = self.proc / "20/task/21"
        thread.mkdir()
        (thread / "children").write_text("30 ")

    def process(self, pid, parent, pss, children):
        directory = self.proc / str(pid)
        (directory / "fdinfo").mkdir(parents=True)
        (directory / "stat").write_text(f"{pid} (test ) process) S {parent} " + "0 " * 17 + "1234 0")
        (directory / "smaps_rollup").write_text(f"Rss: 900 kB\nPss: {pss} kB\n")
        task = directory / "task" / str(pid)
        task.mkdir(parents=True)
        (task / "children").write_text(children)

    def sample(self, host=10):
        return subprocess.run([BINARY, str(host), "20", self.proc], text=True, capture_output=True)

    def test_counts_distinct_clients_in_one_browser(self):
        client = ("drm-driver: amdgpu\ndrm-client-id: 82\ndrm-pdev: 0000:e4:00.0\n"
                  "drm-resident-gtt: 2 MiB\ndrm-resident-vram: 12 KiB\n")
        for path in ("20/fdinfo/4", "30/fdinfo/5", "30/fdinfo/6"):
            (self.proc / path).write_text(client)
        (self.proc / "30/fdinfo/7").write_text(client.replace("e4:", "e5:"))
        (self.proc / "30/fdinfo/8").write_text("pos: 0\n")
        (self.proc / "40/fdinfo/1").write_text(client.replace("82", "83"))
        result = self.sample()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), dict(
            browserPid=20, startTicks=1234, processes=2, pssBytes=135 * 1024,
            drmClients=2, residentGttBytes=4 * 1024**2, residentVramBytes=24 * 1024))

    def test_rejects_wrong_host(self):
        self.assertNotEqual(self.sample(host=40).returncode, 0)

    def test_missing_worker_is_not_a_zero_measurement(self):
        (self.proc / "30/stat").unlink()
        result = self.sample()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")

    def test_incomplete_gpu_counters(self):
        (self.proc / "30/fdinfo/2").write_text("drm-driver: amdgpu\ndrm-client-id: 5\n")
        self.assertNotEqual(self.sample().returncode, 0)


if __name__ == "__main__":
    unittest.main()
