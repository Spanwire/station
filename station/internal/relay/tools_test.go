package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hub's agent API (a copy of Spanwire's openapi.agent.json in testdata) gives the six agent tools, with the
// names the hub's MCP server uses.
func TestToolsFromTheHubsAgentAPI(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "openapi.agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	tools, err := Tools(spec)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name+" "+tl.method+" "+tl.path)
	}
	want := "check_inbox POST /inbox,list_agents GET /agents,list_workspaces GET /workspaces,search_messages GET /messages,send_message POST /messages,subscribe POST /inbox/subscribe"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("%s", got)
	}
	for _, tl := range tools {
		if tl.Name == "search_messages" && (!strings.Contains(string(tl.InputSchema), `"query"`) || len(tl.query) == 0) {
			t.Errorf("search_messages %s %v", tl.InputSchema, tl.query)
		}
		if tl.Name == "send_message" && (!strings.Contains(string(tl.InputSchema), `"required":["to","text"]`)) {
			t.Errorf("send_message %s", tl.InputSchema)
		}
	}
}
