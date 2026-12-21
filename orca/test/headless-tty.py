#!/usr/bin/env python3
"""Test hidden input and terminal restoration on Linux with a disposable peer."""
import os
import pty
import select
import signal
import subprocess
import sys
import tempfile
import termios
import time
from pathlib import Path


def check(exe, case):
    marker = b"tty-fixture-123"  # deliberately too short; never sent to an upstream.
    master, slave = pty.openpty()
    before = termios.tcgetattr(slave)
    with tempfile.TemporaryDirectory() as home:
        p = subprocess.Popen([exe, "run", "--remote", "https://127.0.0.1:1"],
                             env={"HOME": home, "CODEX_HOME": home}, stdin=slave, stdout=slave, stderr=slave)
        seen = bytearray()
        try:
            deadline = time.monotonic() + 4
            while b"(hidden):" not in seen:
                ready, _, _ = select.select([master], [], [], max(0, deadline - time.monotonic()))
                if not ready:
                    raise RuntimeError("hidden prompt not shown; use a test host with free port 8792")
                seen.extend(os.read(master, 1024))
            assert not (termios.tcgetattr(slave)[3] & termios.ECHO), "echo enabled at prompt"
            os.write(master, marker)
            if case == "external-stop":
                p.send_signal(signal.SIGTERM)
            else:
                os.write(master, b"\x03" if case == "cancel" else b"\r")
            assert p.wait(timeout=4) == (2 if case == "invalid-entry" else 0)
            while select.select([master], [], [], 0.01)[0]:
                seen.extend(os.read(master, 1024))
            assert marker not in seen, "input echoed"
            assert termios.tcgetattr(slave) == before, "terminal settings not restored"
            assert not list(Path(home).iterdir()), "prompt wrote a file"
        finally:
            if p.poll() is None:
                p.kill()
                p.wait()
            os.close(master)
            os.close(slave)


if __name__ == "__main__":
    for case in ("cancel", "invalid-entry", "external-stop"):
        check(str(Path(sys.argv[1]).resolve(strict=True)), case)
        print(f"{case}: input hidden; original terminal state restored")
