package wire

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Protocol 19: a task's repository token (Spanwire #576, station #205, ADR 0059).
func TestProtocol19Credential(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	carries := map[string]bool{}
	for _, a := range s.Station.Agents {
		carries[a.ID] = a.RepositoryTokens
	}
	if !carries[AgentClaudeCode] || carries[AgentQwenCode] {
		t.Fatalf("repositoryTokens %v", carries)
	}
	if r := s.Sessions[0].Repositories; len(r) != 1 || r[0].Task == "" || r[0].Host != "github.com" || r[0].Path != "acme/widgets.git" || r[0].ExpiresAt == "" {
		t.Fatalf("repositories %+v", r)
	}
	var c Command
	roundTrip(t, "command-credential.json", &c)
	if c.Action != ActionCredential {
		t.Fatalf("action %s", c.Action)
	}
	var given CredentialArgs
	if err := json.Unmarshal(c.Args, &given); err != nil || given.SessionID == "" || given.Task == "" || given.Repository == nil || given.Repository.Secret == "" {
		t.Fatalf("%+v %v", given, err)
	}
	roundTrip(t, "command-credential-forget.json", &c)
	var forget CredentialArgs
	if err := json.Unmarshal(c.Args, &forget); err != nil || forget.Task != given.Task || forget.Repository != nil {
		t.Fatalf("%+v %v", forget, err)
	}
	sent, _ := json.Marshal(Ok(struct{}{}))
	if want := strings.Join(strings.Fields(string(fixture(t, "result-credential.json"))), ""); want != string(sent) {
		t.Fatalf("a credential taken is answered with %s, want %s", sent, want)
	}
	var refused Result
	roundTrip(t, "result-credential-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("%+v", refused)
	}
	if Protocol < 19 {
		t.Fatalf("protocol %d", Protocol)
	}
}

// A credential never shows its secret when it is printed, whichever verb a log line uses.
func TestCredentialHidesItsSecret(t *testing.T) {
	c := RepositoryCredential{Host: "github.com", Path: "acme/widgets.git", Username: "x-access-token", Secret: "ghu_secret0123", ExpiresAt: "2026-12-29T18:00:00Z"}
	for _, shown := range []string{fmt.Sprint(c), fmt.Sprintf("%v %s %+v %#v", c, c, c, c), fmt.Sprint(&c)} {
		if strings.Contains(shown, c.Secret) {
			t.Fatalf("%q shows the secret", shown)
		}
	}
	if !strings.Contains(c.String(), "github.com/acme/widgets.git") {
		t.Fatal(c.String())
	}
}
