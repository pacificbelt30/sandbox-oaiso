"""Pause a running worker from the public dashboard, with a real PTY."""
import fcntl
import os
import pty
import select
import struct
import subprocess
import sys
import termios
import time

binary, config, worker = sys.argv[1:]
master, slave = pty.openpty()
original = termios.tcgetattr(slave)
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 110, 0, 0))
screen = Screen(rows=30, columns=110)
process = subprocess.Popen(
    [binary, "--config", config, "ui"], stdin=slave, stdout=slave, stderr=slave,
    env=os.environ | {"TERM": "xterm-256color"}, start_new_session=True,
    preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0),
)


def step(keys, *markers):
    previous = screen.received
    if keys:
        os.write(master, keys)
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline and process.poll() is None:
        if select.select([master], [], [], .1)[0]:
            screen.feed(os.read(master, 65536))
            text = screen.text()
            if screen.received > previous and all(marker in text for marker in markers):
                return
    raise AssertionError(("missing auth proxy TUI markers", markers))


try:
    step(b"", b"sort=name")
    step(b"/name:" + worker.encode() + b"\r", worker.encode())
    step(b"Y", b"1 active")
    step(b"T", b"mean headers")
    step(b"W", "Traffic · ".encode() + worker.encode(), b"header samples")
    step(b"D", b"Local checks")
    step(b"E", b"disconnect")
    step(b"A", b"Auth proxy \xc2\xb7 alerts")
    step(b"\x1b", b"Enter session", b"1 active")
    step(b"I", b"Credentials")
    # The info screen also shows "active". Wait for the list before sending
    # Enter so a delayed redraw cannot turn Esc followed by Enter into Alt+Enter.
    step(b"\x1b", b"Enter session", b"1 active", worker.encode())
    step(b"\r", b"requests 1/2")
    assert worker.encode() in screen.text()
    step(b"\t\r", b"pause session")
    step(b"\r", b"Budget")  # Cancel is the default.
    step(b"\t\r", b"pause session")
    step(b"\t\r", b"Applied pause")
    step(b"\r", b"1 paused")
    step(b"\x1b", b"sort=name")
    os.write(master, b"q")
    assert process.wait(timeout=10) == 0
    assert termios.tcgetattr(slave) == original
finally:
    if process.poll() is None:
        process.kill()
        process.wait()
    os.close(master)
    os.close(slave)
