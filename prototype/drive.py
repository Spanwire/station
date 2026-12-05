"""Throwaway driver for `claude -p` in stream-json mode (Spanwire/spanwire#222).

Starts Claude Code with stdin/stdout as JSON lines, logs every line both ways
with a timestamp, and lets a scenario write messages and answer control
requests. Not production code: it exists to record what Claude Code does.
"""

import json
import os
import queue
import subprocess
import sys
import threading
import time
import uuid

T0 = time.monotonic()


def ts():
    return f"{time.monotonic() - T0:7.2f}"


class Session:
    def __init__(self, args, cwd, log_path, extra_env=None):
        env = dict(os.environ)
        env.update(extra_env or {})
        self.log = open(log_path, "a", buffering=1)
        self.cmd = ["claude", "-p", "--input-format", "stream-json",
                    "--output-format", "stream-json", "--verbose"] + args
        self.note("spawn " + " ".join(self.cmd))
        self.p = subprocess.Popen(self.cmd, cwd=cwd, stdin=subprocess.PIPE,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  text=True, bufsize=1, env=env)
        self.events = queue.Queue()
        self.all = []
        threading.Thread(target=self._read, daemon=True).start()
        threading.Thread(target=self._err, daemon=True).start()

    def note(self, s):
        self.log.write(f"{ts()} ## {s}\n")
        print(f"{ts()} ## {s}", flush=True)

    def _read(self):
        for line in self.p.stdout:
            line = line.rstrip("\n")
            self.log.write(f"{ts()} <- {line}\n")
            try:
                ev = json.loads(line)
            except ValueError:
                ev = {"type": "_raw", "line": line}
            self.all.append(ev)
            self.events.put(ev)
        self.events.put({"type": "_eof"})

    def _err(self):
        for line in self.p.stderr:
            self.log.write(f"{ts()} !! {line.rstrip()}\n")

    def send(self, obj):
        line = json.dumps(obj)
        self.log.write(f"{ts()} -> {line}\n")
        self.p.stdin.write(line + "\n")
        self.p.stdin.flush()

    def user(self, text, **extra):
        msg = {"type": "user", "message": {"role": "user", "content": text},
               "parent_tool_use_id": None, "session_id": ""}
        msg.update(extra)
        self.send(msg)

    def control(self, subtype, **fields):
        rid = "req_" + uuid.uuid4().hex[:8]
        self.send({"type": "control_request", "request_id": rid,
                   "request": {"subtype": subtype, **fields}})
        return rid

    def respond(self, request_id, response):
        self.send({"type": "control_response",
                   "response": {"subtype": "success", "request_id": request_id,
                                "response": response}})

    def wait(self, pred, timeout=120):
        """Wait for an event matching pred; returns it or None on timeout/EOF."""
        end = time.monotonic() + timeout
        while True:
            left = end - time.monotonic()
            if left <= 0:
                return None
            try:
                ev = self.events.get(timeout=left)
            except queue.Empty:
                return None
            if ev.get("type") == "_eof":
                self.note("EOF")
                return None
            if pred(ev):
                return ev

    def close(self):
        try:
            self.p.stdin.close()
        except Exception:
            pass
        try:
            self.p.wait(timeout=30)
        except subprocess.TimeoutExpired:
            self.p.kill()
        self.note(f"exit {self.p.returncode}")


def is_type(t, sub=None):
    return lambda e: e.get("type") == t and (sub is None or e.get("subtype") == sub)


def text_of(ev):
    out = []
    for c in ev.get("message", {}).get("content", []) or []:
        if isinstance(c, dict) and c.get("type") == "text":
            out.append(c["text"])
    return " ".join(out)


if __name__ == "__main__":
    print("import me from a scenario", file=sys.stderr)
