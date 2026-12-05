"""Q1: a user message written on stdin while a turn runs."""
import sys, time
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, is_type, text_of

cwd, log = sys.argv[1], sys.argv[2]
s = Session(["--model", "haiku", "-n", "proto-q1", "--allowedTools", "Bash",
             "--replay-user-messages"], cwd, log)
s.user("Run the shell command `sleep 10; echo slept` with the Bash tool, then reply with exactly FIRST-DONE.")
# wait until the tool call is under way, then write the second message mid-turn
s.wait(lambda e: e.get("type") == "assistant" and "tool_use" in str(e.get("message", {}).get("content")), 60)
s.note("tool_use seen, sending second message mid-turn")
s.user("Second message: reply with exactly SECOND-SEEN.")
s.user("Third message: reply with exactly THIRD-SEEN.")
results = 0
while results < 3:
    ev = s.wait(lambda e: e.get("type") in ("result", "assistant", "user"), 120)
    if ev is None:
        break
    if ev["type"] == "assistant":
        s.note("assistant: " + text_of(ev)[:120])
    if ev["type"] == "result":
        results += 1
        s.note(f"result #{results}: {ev.get('subtype')} {str(ev.get('result'))[:120]}")
s.close()
