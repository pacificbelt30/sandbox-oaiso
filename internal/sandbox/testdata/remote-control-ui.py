"""Verify explicit startup and shutdown through the installed dashboard."""
import fcntl
import json
import os
from pathlib import Path
import pty
import select
import struct
import subprocess
import sys
import termios
import time

binary, config, profile = sys.argv[1:]
base = [binary, "--config", config, "--auth-profile", profile]
state = Path.home() / ".local/state/oaiso/remote-control"


def dashboard(start):
    screen = Screen(rows=24, columns=80)
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
    process = subprocess.Popen(
        base + ["ui"], stdin=slave, stdout=slave, stderr=slave,
        env=os.environ | {"TERM": "xterm-256color", "LANG": "C.UTF-8"},
        start_new_session=True, preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0),
    )

    def wait(*markers):
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline and process.poll() is None:
            if all(marker in screen.text() for marker in markers):
                return
            if select.select([master], [], [], .1)[0]:
                screen.feed(os.read(master, 65536))
        raise AssertionError(("missing dashboard controls", markers))

    try:
        wait(b"Actions F2")
        os.write(master, b" Y")
        if start:
            wait(b"Stopped", b"Start options", profile.encode())
            os.write(master, b"s")
            wait(b"Start Remote Control", b"Cancel")
            os.write(master, b"\r")  # Cancel is the default.
            wait(b"Stopped", b"Start options")
            assert not state.exists(), "dashboard opened a controller without approval"
            os.write(master, b"s")
            wait(b"Start Remote Control", b"Cancel")
            os.write(master, b"\t\r")
            wait(b"connected", b"Session started", b"Devices")
        else:
            wait(b"connected", b"Devices", profile.encode())
            os.write(master, b"x")
            wait(b"Stop Remote Control", b"Cancel")
            os.write(master, b"\t\r")
            wait(b"Stopped", b"Session stopped")
        os.write(master, b"\x1b")
        wait(b"Actions F2")
        os.write(master, b"q")
        assert process.wait(timeout=10) == 0
    finally:
        if process.poll() is None:
            process.kill()
            process.wait(timeout=10)
        os.close(master)
        os.close(slave)


dashboard(True)
status = subprocess.check_output(base + ["remote-control", "status", "--json"], timeout=30)
assert json.loads(status)["mode"] == "background"
dashboard(False)
