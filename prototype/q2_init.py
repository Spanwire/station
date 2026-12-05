"""Q2b: does the SDK initialize handshake route permission prompts to the host
without --permission-prompt-tool stdio? Also records the initialize response."""
import sys
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log = sys.argv[1], sys.argv[2]
extra = sys.argv[3:]
s = Session(["--model", "haiku", "-n", "proto-q2-init"] + extra, cwd, log)
rid = s.control("initialize", hooks=None)
ev = s.wait(lambda e: e.get("type") == "control_response", 30)
s.note("initialize response keys: " + str(list((ev or {}).get("response", {}).get("response", {}).keys())))
s.user("Use the Bash tool to run exactly: touch proto-perm-init.txt   then reply PERM-DONE, or PERM-REFUSED if refused.")
while True:
    ev = s.wait(lambda e: e.get("type") in ("control_request", "result"), 120)
    if ev is None:
        break
    if ev["type"] == "control_request":
        s.note("control_request " + ev["request"].get("subtype"))
        s.respond(ev["request_id"], {"behavior": "allow", "updatedInput": ev["request"].get("input", {})})
    else:
        s.note("result: " + str(ev.get("result"))[:100])
        break
s.close()
