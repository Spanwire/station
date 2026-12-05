"""Q5: the same questions through ACP (@agentclientprotocol/claude-agent-acp),
using the installed Claude Code via CLAUDE_CODE_EXECUTABLE.

argv: cwd log adapter_js
"""
import itertools, json, os, queue, subprocess, sys, threading, time

cwd, log_path, adapter = sys.argv[1], sys.argv[2], sys.argv[3]
T0 = time.monotonic()
log = open(log_path, "a", buffering=1)
ids = itertools.count(1)
pending = {}
inbox = queue.Queue()


def ts():
    return f"{time.monotonic() - T0:7.2f}"


def note(s):
    log.write(f"{ts()} ## {s}\n")
    print(f"{ts()} ## {s}", flush=True)


def start():
    env = dict(os.environ, CLAUDE_CODE_EXECUTABLE="/root/.local/bin/claude", ANTHROPIC_MODEL="haiku")
    p = subprocess.Popen(["node", adapter], cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=subprocess.PIPE, text=True, bufsize=1, env=env)

    def rd():
        for line in p.stdout:
            log.write(f"{ts()} <- {line.rstrip()}\n")
            try:
                m = json.loads(line)
            except ValueError:
                continue
            if "id" in m and ("result" in m or "error" in m) and m["id"] in pending:
                pending.pop(m["id"]).put(m)
            else:
                inbox.put(m)

    def er():
        for line in p.stderr:
            log.write(f"{ts()} !! {line.rstrip()}\n")
    threading.Thread(target=rd, daemon=True).start()
    threading.Thread(target=er, daemon=True).start()
    return p


def send(p, obj):
    log.write(f"{ts()} -> {json.dumps(obj)}\n")
    p.stdin.write(json.dumps(obj) + "\n")
    p.stdin.flush()


def call(p, method, params, wait=True, timeout=180):
    i = next(ids)
    q = queue.Queue()
    pending[i] = q
    send(p, {"jsonrpc": "2.0", "id": i, "method": method, "params": params})
    if not wait:
        return q
    return q.get(timeout=timeout)


def pump(p, until_q, answer="allow", timeout=180):
    """Handle agent->client requests and updates until until_q yields."""
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        try:
            return until_q.get_nowait()
        except queue.Empty:
            pass
        try:
            m = inbox.get(timeout=0.2)
        except queue.Empty:
            continue
        if m.get("method") == "session/request_permission":
            opts = m["params"]["options"]
            note("request_permission: " + json.dumps(m["params"])[:700])
            kind = "allow_once" if answer == "allow" else "reject_once"
            opt = next((o for o in opts if o["kind"] == kind), opts[0])
            send(p, {"jsonrpc": "2.0", "id": m["id"], "result": {"outcome": {"outcome": "selected", "optionId": opt["optionId"]}}})
        elif m.get("method") == "session/update":
            u = m["params"]["update"]
            k = u.get("sessionUpdate")
            if k == "agent_message_chunk":
                note("chunk: " + json.dumps(u.get("content", {}).get("text", ""))[:80])
            elif k not in ("agent_thought_chunk", "available_commands_update", "usage_update"):
                note(f"update {k}: " + json.dumps(u)[:200])
        elif "id" in m and "method" in m:
            note("unhandled request " + m["method"])
            send(p, {"jsonrpc": "2.0", "id": m["id"], "error": {"code": -32601, "message": "not supported"}})
    return None


p = start()
r = call(p, "initialize", {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False}})
note("initialize: " + json.dumps(r)[:600])
r = call(p, "session/new", {"cwd": cwd, "mcpServers": []})
note("session/new: " + json.dumps(r)[:600])
sid = r["result"]["sessionId"]

# permission prompt
q = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Use the Bash tool to run exactly: touch proto-acp.txt  then reply ACP-DONE."}]}, wait=False)
note("prompt 1 result: " + json.dumps(pump(p, q))[:300])

# a second prompt while one is running
q1 = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Run `sleep 8; echo slept` with the Bash tool, then reply FIRST-DONE."}]}, wait=False)
time.sleep(4)
note("sending second prompt while first runs")
q2 = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Reply with exactly SECOND-SEEN."}]}, wait=False)
note("prompt 1b result: " + json.dumps(pump(p, q1))[:300])
note("prompt 2 result: " + json.dumps(pump(p, q2))[:300])

# restart: kill the adapter, start again, load the session
note("killing adapter")
p.kill()
p.wait()
time.sleep(1)
p = start()
call(p, "initialize", {"protocolVersion": 1, "clientCapabilities": {}})
for method in ("session/resume", "session/load"):
    q = call(p, method, {"sessionId": sid, "cwd": cwd, "mcpServers": []}, wait=False)
    r = pump(p, q, timeout=60)
    note(f"{method}: " + json.dumps(r)[:300])
    if r and "result" in r:
        break
q = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "What did the first command you ran in this session do? One line."}]}, wait=False)
note("after restart: " + json.dumps(pump(p, q))[:300])
p.stdin.close()
p.terminate()
p.wait()
note(f"session id {sid}")
