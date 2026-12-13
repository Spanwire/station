package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
)

// RemoteControlLink is the Remote Control link (Claude Code's bridgeSessionId) a transcript names last, and whether
// it names one at all. An empty link with ok is a link Claude Code closed: the process ended or Remote Control went
// off. A resumed session goes on with the link its transcript names, which keeps the Claude app's conversation.
func RemoteControlLink(path string) (link string, ok bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"bridge-session"`)) {
			continue
		}
		var e struct {
			Type            string `json:"type"`
			BridgeSessionID string `json:"bridgeSessionId"`
		}
		if json.Unmarshal(line, &e) == nil && e.Type == "bridge-session" {
			link, ok = e.BridgeSessionID, true
		}
	}
	return link, ok, sc.Err()
}
