"""Q2: permission prompts with --permission-prompts host.

argv: cwd log answer [extra claude args...]
answer: allow | deny | never  (what the host does with each can_use_tool)
"""
import sys
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log, answer = sys.argv[1], sys.argv[2], sys.argv[3]
extra = sys.argv[4:]
s = Session(["--model", "haiku", "-n", f"proto-q2-{answer}"] + extra, cwd, log)
s.user("Use the Bash tool to run exactly: touch proto-perm-" + answer +
       ".txt   then reply PERM-DONE, or PERM-REFUSED if the tool was refused.")
timeout = 600 if answer == "never" else 120
while True:
    ev = s.wait(lambda e: e.get("type") in ("control_request", "result", "assistant"), timeout)
    if ev is None:
        s.note("timeout/EOF without result")
        break
    if ev["type"] == "control_request":
        req = ev["request"]
        s.note(f"control_request {req.get('subtype')} tool={req.get('tool_name')}")
        if answer == "allow":
            s.respond(ev["request_id"], {"behavior": "allow", "updatedInput": req.get("input", {})})
        elif answer == "deny":
            s.respond(ev["request_id"], {"behavior": "deny", "message": "Denied from Spanwire (prototype)."})
        else:
            s.note("not answering")
    elif ev["type"] == "assistant":
        s.note("assistant: " + text_of(ev)[:160])
    else:
        s.note(f"result {ev.get('subtype')}: {str(ev.get('result'))[:160]}")
        break
s.close()
