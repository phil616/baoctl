"""Exercise the release executable with a real Windows pseudo console."""
from pathlib import Path
import select
import subprocess
import sys
import time
from winpty import PtyProcess

exe, address, base = sys.argv[1:]
base = Path(base)
prefix = [exe, "--state-dir", str(base / "state")]
password = "fictional-integration-password"


def interact(args, prompts):
    proc = PtyProcess.spawn(prefix + args, dimensions=(35, 180))
    transcript = pending = ""
    deadline = time.monotonic() + 30
    try:
        while proc.isalive():
            if time.monotonic() >= deadline:
                raise AssertionError(f"console timeout waiting for {prompts[0][0] if prompts else 'exit'}")
            if not select.select([proc.fileobj], [], [], .25)[0]:
                continue
            try:
                data = proc.read(4096)
            except EOFError:
                break
            transcript += data
            pending += data
            if prompts and prompts[0][0] in pending:
                label, response = prompts.pop(0)
                if label == "输入 yes":
                    other = subprocess.run(prefix + ["status"], capture_output=True, timeout=5)
                    assert other.returncode and "已有 baoctl".encode() in other.stderr, "missing process lock"
                proc.write(response + "\r")
                pending = ""
        assert not prompts and proc.wait() == 0, "interactive command failed"
        assert password not in transcript, "password echoed"
    finally:
        proc.close(force=True)


def login():
    return [("管理员用户名", "test-admin"), ("管理员密码（不回显）", password)]


interact(["init", "--address", address, "--machine", "windows-ci", "--apps", "",
          "--output-dir", str(base / "output")], [("输入 yes", "yes"), *login()])
for kind in ("apps", "files"):
    args = ["app-a", "--typename", kind]
    interact(["app", "add", *args], login())
    subprocess.run(prefix + ["sync", *args], check=True, stdin=subprocess.DEVNULL)
subprocess.run(prefix + ["doctor"], check=True)
subprocess.run(prefix + ["status"], check=True)
assert (base / "output" / "app-a" / "prod" / "hello.txt").read_bytes() == b"hello"
assert b"PASSWORD=fictional-test-value\n" in (base / "output" / "app-a.env").read_bytes()
