package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoteControlLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"type":"user","message":{"content":"the bridge-session word in a prompt"}}` + "\n")
	if _, ok, err := RemoteControlLink(path); ok || err != nil {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
	write(`{"type":"bridge-session","sessionId":"a","bridgeSessionId":"cse_1","lastSequenceNum":3}
{"type":"assistant"}
{"type":"bridge-session","sessionId":"a","bridgeSessionId":"cse_2","lastSequenceNum":9}
`)
	if link, ok, err := RemoteControlLink(path); link != "cse_2" || !ok || err != nil {
		t.Fatalf("%q %v %v", link, ok, err)
	}
	write(`{"type":"bridge-session","sessionId":"a","bridgeSessionId":"cse_2","lastSequenceNum":9}
{"type":"bridge-session","sessionId":"a","bridgeSessionId":"","lastSequenceNum":0}
`)
	if link, ok, _ := RemoteControlLink(path); link != "" || !ok {
		t.Fatalf("a closed link: %q %v", link, ok)
	}
	if _, _, err := RemoteControlLink(filepath.Join(t.TempDir(), "none.jsonl")); err == nil {
		t.Fatal("a missing transcript must be an error")
	}
}
