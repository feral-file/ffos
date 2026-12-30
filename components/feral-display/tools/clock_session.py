"""Launch the native player with a separately installed clock helper."""

import argparse
from contextlib import contextmanager
import os
import socket
import subprocess
import sys


@contextmanager
def session(helper, log):
    # The privileged process only receives demand bytes. No commands, paths,
    # hardware settings or artwork data come from the renderer.
    host, monitor = socket.socketpair()
    with host, monitor:
        with subprocess.Popen(helper, stdin=monitor, stdout=log) as process:
            monitor.close()
            try:
                yield host.fileno()
            finally:
                host.shutdown(socket.SHUT_WR)
                host.close()
                if process.wait(timeout=5):
                    raise RuntimeError("Clock helper failed, verify automatic mode")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("player", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if not args.player or os.geteuid() == 0:
        parser.error("Run the player as a regular user")
    helper = ["sudo", "-n", "/usr/bin/python3", "-I", "-u",
              "/usr/local/lib/feral-display/clock_limit.py",
              "--follow", "--mhz", "1800", "--seconds", "300"]
    with session(helper, sys.stderr) as fd:
        env = dict(os.environ, FF_NATIVE_FRAME_BUDGET="1", FF_NATIVE_FRAME_FD=str(fd))
        sys.exit(subprocess.call(args.player, env=env, pass_fds=(fd,)))
