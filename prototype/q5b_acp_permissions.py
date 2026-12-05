"""Q5b: permissions and AskUserQuestion through ACP (@agentclientprotocol/claude-agent-acp),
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
call(p, "initialize", {"protocolVersion": 1, "clientCapabilities": {}})
r = call(p, "session/new", {"cwd": cwd, "mcpServers": []})
sid = r["result"]["sessionId"]
note("set_mode: " + json.dumps(call(p, "session/set_mode", {"sessionId": sid, "modeId": "default"}))[:200])
for ans in ("allow", "deny"):
    q = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": f"Use the Bash tool to run exactly: touch proto-acp-{ans}.txt  then reply DONE, or REFUSED if refused."}]}, wait=False)
    note(f"perm {ans}: " + json.dumps(pump(p, q, answer=ans))[:200])
q = call(p, "session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Use the AskUserQuestion tool to ask me which colour I prefer, options Red and Blue. Then reply CHOSEN=<answer>."}]}, wait=False)
note("question: " + json.dumps(pump(p, q))[:300])
p.stdin.close(); p.terminate(); p.wait()
note(f"session id {sid}")
