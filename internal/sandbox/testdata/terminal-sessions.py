"""Host PTY acceptance. No input is submitted to an AI provider."""
import base64
import fcntl
import json
import os
import pty
import select
import struct
import subprocess
import sys
import termios
import time

binary, image, project, name = sys.argv[1:]
launch = ["run", "--image", image, "--project", project, "--name", name, "--no-ai",
          "--agent", "shell", "--no-internet", "--profile-size", "compact",
          "--shell-type", "bash"]
detach = b"\x10\x11"


class Terminal:
    def __init__(self, *args):
        self.master, self.slave = pty.openpty()
        self.before = termios.tcgetattr(self.slave)
        fcntl.ioctl(self.slave, termios.TIOCSWINSZ, struct.pack("HHHH", 35, 130, 0, 0))
        self.screen = Screen(35, 130)
        self.proc = subprocess.Popen([binary, *args], cwd=project,
                                     stdin=self.slave, stdout=self.slave, stderr=self.slave,
                                     env=os.environ | {"TERM": "xterm-256color"},
                                     start_new_session=True,
                                     preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0))

    def __enter__(self):
        return self

    def __exit__(self, *args):
        if self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait()
        if self.master is not None:
            os.close(self.master)
        os.close(self.slave)

    def send(self, data):
        assert os.write(self.master, data) == len(data)

    def expect(self, marker, timeout=35):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if marker in self.screen.text():
                return
            if select.select([self.master], [], [], .1)[0]:
                self.screen.feed(os.read(self.master, 65536))
            elif self.proc.poll() is not None:
                break
        raise RuntimeError("missing %r, status=%s, screen=%r" %
                           (marker, self.proc.poll(), self.screen.text().split()[-80:]))

    def finish(self, data):
        self.send(data)
        deadline = time.monotonic() + 35
        while self.proc.poll() is None and time.monotonic() < deadline:
            if select.select([self.master], [], [], .1)[0]:
                self.screen.feed(os.read(self.master, 65536))
        assert self.proc.poll() == 0, (self.proc.returncode, self.screen.text().split()[-40:])
        assert termios.tcgetattr(self.slave) == self.before, "host PTY not restored"

    def hangup(self):
        os.close(self.master)
        self.master = None
        self.proc.wait(timeout=10)


def sessions():
    return json.loads(subprocess.check_output([binary, "sessions", name, "--json"], timeout=15))


# Losing the initial connection must inhibit automatic foreground cleanup.
with Terminal(*launch) as term:
    term.expect(b"starting interactive shell", 100)
    term.send(b"v=original; printf 'PTY-%s\\n' \"$v\"\r")
    term.expect(b"PTY-original")
    term.finish(detach)
info, = sessions()
assert not info["has_controller"] and info["state"] == "running"
with Terminal("attach", name) as term:
    term.expect(b"PTY-original")
    term.send(b"printf 'HUP-%s\\n' \"$v\"\r")
    term.expect(b"HUP-original")
    term.hangup()
deadline = time.monotonic() + 10
while sessions()[0]["has_controller"]:
    assert time.monotonic() < deadline, "lost client kept control"
    time.sleep(.05)
with Terminal("attach", name) as term:
    term.expect(b"HUP-original")
    term.send(b"printf 'INT-%s\\n' ready; sleep 60\r")
    term.expect(b"INT-ready")
    term.send(b"\x03")
    term.send(b"printf 'BACK-%s\\n' \"$v\"\r")
    term.expect(b"BACK-original")
    term.finish(detach)
print("PASS: foreground detach, PTY hangup, reattach, SIGINT forwarding and terminal restore", flush=True)

with Terminal("shell", name, "--shell", "bash", "--request-id", "pty-child") as child:
    child.expect(b"$")
    child.send("v=日本語; printf 'SHELL-%s\\n' \"$v\"\r".encode())
    child.expect("SHELL-日本語".encode())
    child.finish(detach)
main, related = sessions()
assert main["session_id"] == related["parent_session_id"] == info["session_id"]
with Terminal("attach", name, "--session", related["session_id"]) as child:
    child.expect("SHELL-日本語".encode())
    child.finish(b"exit\r")
assert sessions()[1]["state"] == "exited"
print("PASS: related shell CLI, UTF-8, shell reattach and independent exit", flush=True)

with Terminal("ui") as ui:
    ui.expect(b"sort=name")
    ui.send(b"/id:" + main["worker_id"].encode() + b"\r")
    ui.expect(b"filter=")
    ui.send(b"\x1bOR")  # F3, xterm
    ui.expect(b"+ Shell")
    ui.send(b"\r")
    ui.expect(b"[Main]")
    ui.expect(b"BACK-original")
    ui.send(b"\x10n")
    ui.expect(b"[Shell 1]")
    ui.send(b"printf 'UI-%s\\n' related\r")
    ui.expect(b"UI-related")
    ui.send(b"\x10[")
    ui.expect(b"[Main]")
    assert b"UI-related" not in ui.screen.text()
    ui.send(b"\x10]")
    ui.expect(b"UI-related")
    ui.send(detach)
    ui.expect(b"[Main]")
    ui.send(b"\x10d")
    ui.expect(b"sort=name")
    ui.finish(b"q")
main, ended, child = sessions()
assert all(not row["has_controller"] for row in (main, ended, child))
assert child["state"] == "running" and child["parent_session_id"] == main["session_id"]
print("PASS: F3, + Shell, tab switching, tab detach and return to dashboard", flush=True)

with Terminal("attach", name) as term:
    term.expect(b"BACK-original")
    term.finish(b"exit\r")
assert all(row["state"] == "exited" for row in sessions())
subprocess.run([binary, "rm", "--force", name], check=True, timeout=60)
with Terminal(*launch) as term:
    term.expect(b"starting interactive shell", 100)
    term.finish(b"exit\r")
assert subprocess.run([binary, "sessions", name], capture_output=True, timeout=10).returncode != 0
print("PASS: attach retains exited workers, foreground run cleans up on observed primary exit", flush=True)

# Use the default automatic selection on the actual detached CLI path too.
subprocess.run([binary, *launch, "--detach"], check=True, timeout=100)
assert not sessions()[0]["has_controller"]

# Exercise the actual local API adapter and its pipe-scoped attachment owner.
# An EOF after a confirmed write must leave the process available to the CLI.
with subprocess.Popen([binary, "api", "stdio"], cwd=project, stdin=subprocess.PIPE,
                      stdout=subprocess.PIPE) as api:
    def call(i, method, **params):
        api.stdin.write(json.dumps(dict(version=1, id=i, method=method, params=params,
                                        timeout_ms=20000)).encode() + b"\n")
        api.stdin.flush()
        assert select.select([api.stdout], [], [], 25)[0], method
        response = json.loads(api.stdout.readline())
        assert response["id"] == i and not response.get("error"), (method, response.get("error"))
        return response["result"]

    try:
        capabilities = call(1, "open", options={})
        assert "terminal-sessions-v1" in capabilities["node"]["Features"]
        primary, = call(2, "list_sessions", worker_id=sessions()[0]["worker_id"])
        handle = call(3, "attach", worker_id=primary["worker_id"], session_id=primary["session_id"], mode="control")
        data = b"printf 'API-%s\\n' alive\r"
        sent = call(4, "write_input", attachment_id=handle["attachment_id"], seq=1,
                    data=base64.b64encode(data).decode("ascii"))
        assert sent["seq"] == 1 and sent["accepted"] == len(data)
        api.stdin.close()
        assert api.wait(timeout=15) == 0
    finally:
        if api.poll() is None:
            api.kill()
assert not sessions()[0]["has_controller"]
with Terminal("attach", name) as term:
    term.expect(b"starting interactive shell")
    term.expect(b"API-alive")
    term.finish(detach)
print("PASS: run --detach, local API control, EOF release and CLI reattach", flush=True)
