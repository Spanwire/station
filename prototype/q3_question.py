"""Q3: AskUserQuestion reaching the host, and how it is answered."""
import json, sys
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log = sys.argv[1], sys.argv[2]
s = Session(["--model", "haiku", "-n", "proto-q3", "--permission-prompt-tool", "stdio"], cwd, log)
s.user("Use the AskUserQuestion tool to ask me which colour I prefer, with the options Red and Blue. "
       "Then reply with exactly: CHOSEN=<my answer>.")
while True:
    ev = s.wait(lambda e: e.get("type") in ("control_request", "result"), 120)
    if ev is None:
        break
    if ev["type"] == "control_request":
        req = ev["request"]
        s.note("control_request " + json.dumps(req)[:600])
        if req.get("tool_name") == "AskUserQuestion":
            inp = dict(req["input"])
            q = inp["questions"][0]["question"]
            inp["answers"] = {q: "Blue"}
            s.respond(ev["request_id"], {"behavior": "allow", "updatedInput": inp})
        else:
            s.respond(ev["request_id"], {"behavior": "allow", "updatedInput": req.get("input", {})})
    else:
        s.note("result: " + str(ev.get("result"))[:200])
        break
s.close()
