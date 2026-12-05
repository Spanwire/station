"""Q1b: a message written while a turn generates text with no tool call
(no tool-result boundary to inject at), and one written while idle."""
import sys, time
sys.path.insert(0, __file__.rsplit("/", 1)[0])
from drive import Session, text_of

cwd, log = sys.argv[1], sys.argv[2]
s = Session(["--model", "haiku", "-n", "proto-q1b", "--permission-prompt-tool", "stdio",
             "--replay-user-messages", "--include-partial-messages"], cwd, log)
s.user("Without using any tools, write a 400-word story about a lighthouse. Start it with STORY:")
s.wait(lambda e: e.get("type") == "system" and e.get("subtype") == "thinking_tokens"
       or e.get("type") == "stream_event" and e.get("event", {}).get("type") == "content_block_delta" and e["event"].get("delta", {}).get("type") == "text_delta", 60)
s.note("turn under way, sending second message")
s.user("Second message: reply with exactly SECOND-SEEN.")
n = 0
while n < 2:
    ev = s.wait(lambda e: e.get("type") in ("result", "user", "assistant"), 120)
    if ev is None:
        break
    if ev["type"] == "user" and ev.get("isReplay"):
        s.note("replay of: " + str(ev["message"]["content"])[:60])
    elif ev["type"] == "assistant":
        s.note("assistant: " + text_of(ev)[:60].replace("\n", " "))
    elif ev["type"] == "result":
        n += 1
        s.note(f"result #{n} num_turns={ev.get('num_turns')} queued_turn_count={ev.get('queued_turn_count')}: {str(ev.get('result'))[:60]!r}")
time.sleep(1)
s.note("idle now, sending third message")
s.user("Third message: reply with exactly THIRD-SEEN.")
ev = s.wait(lambda e: e.get("type") == "result", 120)
s.note(f"result: {str(ev and ev.get('result'))[:60]!r}")
s.close()
