"""Q2c: a user message written while a permission prompt waits for the host."""
import sys, time
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log = sys.argv[1], sys.argv[2]
s = Session(["--model", "haiku", "-n", "proto-q2c", "--permission-prompt-tool", "stdio",
             "--replay-user-messages"], cwd, log)
s.user("Use the Bash tool to run exactly: touch proto-q2c.txt   then reply PERM-DONE.")
req = s.wait(lambda e: e.get("type") == "control_request", 60)
s.note("permission pending; sending a user message")
s.user("Also: include the word GIRAFFE in your final reply.")
other = s.wait(lambda e: e.get("type") in ("assistant", "result", "user", "control_request"), 20)
s.note("while pending, got: " + (str(other)[:200] if other else "nothing in 20s"))
s.respond(req["request_id"], {"behavior": "allow", "updatedInput": req["request"]["input"]})
n = 0
while n < 2:
    ev = s.wait(lambda e: e.get("type") in ("result", "user"), 60)
    if ev is None:
        break
    if ev["type"] == "user" and ev.get("isReplay"):
        s.note("replayed (injected) now")
    if ev["type"] == "result":
        n += 1
        s.note(f"result #{n}: {str(ev.get('result'))[:120]!r}")
s.close()
