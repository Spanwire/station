"""Q4: kill the process mid-turn, then --resume the session in stream-json mode.

argv: cwd log signal(KILL|TERM)
"""
import json, os, signal, sys, time
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log, sig = sys.argv[1], sys.argv[2], sys.argv[3]
base = ["--model", "haiku", "--allowedTools", "Bash", "--permission-prompt-tool", "stdio"]
s = Session(base + ["-n", f"proto-q4-{sig.lower()}"], cwd, log)
s.user("Remember the word PELICAN. Reply with exactly OK.")
r = s.wait(lambda e: e.get("type") == "result", 120)
sid = r["session_id"]
s.note(f"turn 1 done, session {sid}")
s.user("Run `sleep 40; echo SLEPT >> proto-q4.txt` with the Bash tool, then reply SLEEP-DONE.")
s.wait(lambda e: e.get("type") == "system" and e.get("subtype") == "task_started", 60)
time.sleep(3)
s.note(f"killing pid {s.p.pid} with SIG{sig} mid-turn")
s.p.send_signal(getattr(signal, "SIG" + sig))
s.p.wait(timeout=30)
s.note(f"old process exit {s.p.returncode}")
time.sleep(2)

r2 = Session(base + ["--resume", sid], cwd, log)
first = r2.wait(lambda e: e.get("type") == "system" and e.get("subtype") == "init", 60)
r2.note(f"resumed init session_id={first and first.get('session_id')} (same={first and first.get('session_id') == sid})")
# does anything run on its own after resume?
auto = r2.wait(lambda e: e.get("type") in ("assistant", "result"), 15)
r2.note("auto activity after resume: " + (json.dumps(auto)[:300] if auto else "none in 15s"))
r2.user("Which word did I ask you to remember? And did the sleep command in the previous turn finish? "
        "Answer in one line: WORD=<word> SLEEP=<finished|interrupted|unknown>.")
res = r2.wait(lambda e: e.get("type") == "result", 120)
r2.note("result: " + str(res and res.get("result"))[:300])
r2.note(f"result session_id={res and res.get('session_id')}")
r2.close()
