"""Q6: is a stream-json session listed by `claude agents --json`, and can it
turn on Remote Control (control request `remote_control`)?"""
import glob, json, subprocess, sys, time
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session

cwd, log = sys.argv[1], sys.argv[2]
extra = sys.argv[3:]
s = Session(["--model", "haiku", "-n", "proto-q6", "--permission-prompt-tool", "stdio"] + extra, cwd, log)
s.user("Reply with exactly HELLO.")
s.wait(lambda e: e.get("type") == "result", 120)


def show(label):
    out = subprocess.run(["claude", "agents", "--json", "--all"], capture_output=True, text=True).stdout
    mine = [a for a in json.loads(out) if a.get("pid") == s.p.pid or (a.get("name") or "").startswith("proto-q6")]
    s.note(f"{label} agents: {json.dumps(mine)}")
    try:
        f = json.load(open(f"/root/.claude/sessions/{s.p.pid}.json"))
        s.note(f"{label} sessions file: bridgeSessionId={f.get('bridgeSessionId')} kind={f.get('kind')} entrypoint={f.get('entrypoint')} status={f.get('status')}")
    except OSError as e:
        s.note(f"{label} no sessions file: {e}")


show("idle")
rid = s.control("remote_control", enabled=True)
ev = s.wait(lambda e: e.get("type") == "control_response" and e["response"].get("request_id") == rid, 60)
s.note("remote_control response: " + json.dumps(ev)[:800])
time.sleep(5)
show("after remote_control")
s.close()
