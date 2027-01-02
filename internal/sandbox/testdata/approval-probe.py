"""Exercise tcell against a live request. Run with the shared Screen fixture."""
import fcntl
import os
import pty
import select
import struct
import subprocess
import sys
import termios
import time

request_id, worker_id, action_path, mode, *command = sys.argv[1:]
master, slave = pty.openpty()
screen = Screen(rows=40, columns=150)
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", screen.rows, screen.columns, 0, 0))
process = subprocess.Popen(
    command, stdin=slave, stdout=slave, stderr=slave,
    env=os.environ | {"TERM": "xterm-256color"}, start_new_session=True,
    preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0),
)


def send(keys):
    os.write(master, keys)


def expect(*markers, absent=()):
    deadline = time.monotonic() + 25
    while time.monotonic() < deadline and process.poll() is None:
        text = screen.text()
        if all(marker in text for marker in markers) and not any(marker in text for marker in absent):
            return
        if select.select([master], [], [], .1)[0]:
            screen.feed(os.read(master, 65536))
    # A terminal may contain sensitive details. Keep it out of the evidence.
    raise AssertionError(("missing approval view", mode, markers, process.poll()))


try:
    if mode == "dashboard":
        expect(b"! 1 pending")
        send(b"!")
    if mode == "board":
        expect(b"awaiting_approval", b"Background fixture", b"approvals")
        send(b"!")
    expect(b"Pending background approvals", request_id.encode(), b"1 pending")
    assert action_path.encode() not in screen.text()
    send(b"\r")
    expect(b"untrusted worker data", worker_id.encode(), request_id.encode(), action_path.encode())
    send(b"a")
    expect(b"Cancel", b"Approve")
    send(b"\r")  # The initial button must always cancel.
    expect(action_path.encode(), absent=(b"Cancel",))
    if mode == "dashboard":
        send(b"d")
        expect(b"Cancel", b"Deny")
        send(b"\t\r")
        expect(b"Recorded deny for " + request_id.encode(), b"No pending approvals.")
    else:
        send(b"q")
        expect(b"Pending background approvals", request_id.encode(), b"1 pending")
    send(b"q")
    if mode == "board":
        expect(b"Background fixture", b"approvals", b"awaiting_approval", absent=(b"Working",))
        send(b"q")
    if mode == "dashboard":
        expect(b"sort=name")
        send(b"q")
    assert process.wait(timeout=10) == 0
finally:
    if process.poll() is None:
        process.kill()
        process.wait()
    os.close(master)
    os.close(slave)
