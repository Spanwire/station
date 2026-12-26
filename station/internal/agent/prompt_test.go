package agent

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/wire"
)

const pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// blocksPrompt is a session/prompt with the content blocks given as JSON.
func blocksPrompt(blocks string) string {
	return `{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"` + sid + `","prompt":[` + blocks + `]}}`
}

func image(mime, data string) string {
	return `{"type":"image","mimeType":"` + mime + `","data":"` + data + `"}`
}

func TestPromptWithImages(t *testing.T) {
	f := Filter{Images: true}
	for name, blocks := range map[string]string{
		"text, then an image":     `{"type":"text","text":"what is this?"},` + image("image/png", pixel),
		"an image without a text": image("image/webp", pixel),
		"two images":              image("image/jpeg", pixel) + "," + image("image/gif", pixel),
	} {
		out, err := f.Inbound(msg(t, blocksPrompt(blocks)), sid, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got struct {
			Prompt json.RawMessage `json:"prompt"`
		}
		_ = json.Unmarshal(out.Params, &got)
		if string(got.Prompt) != "["+blocks+"]" {
			t.Errorf("%s: relayed as %s", name, got.Prompt)
		}
	}
}

// What an image block says beside its type, format and data stays behind: a uri could name a path or an address the
// agent would read (ADR 0012).
func TestImageBlockIsRebuilt(t *testing.T) {
	out, err := Filter{Images: true}.Inbound(msg(t, blocksPrompt(
		`{"type":"image","mimeType":"image/png","data":"`+pixel+`","uri":"file:///etc/passwd","_meta":{"x":1},"text":"y"}`)), sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out.Params); strings.Contains(s, "passwd") || strings.Contains(s, "_meta") || strings.Contains(s, `"text"`) || !strings.Contains(s, pixel) {
		t.Fatalf("relayed %s", s)
	}
}

func TestPromptImagesRefused(t *testing.T) {
	big := base64.StdEncoding.EncodeToString(make([]byte, wire.MaxPromptBytes))
	for _, c := range []struct {
		name, blocks, why string
		images            bool
	}{
		{"the agent takes none", image("image/png", pixel), "takes no images", false},
		{"not an image", image("text/html", pixel), "text/html", true},
		{"a format with parameters", image("image/png;x=/etc", pixel), "image/png;x=/etc", true},
		{"not base64", image("image/png", "file:///etc/passwd"), "base64", true},
		{"no data", image("image/png", ""), "no data", true},
		{"too large", image("image/png", big), "5 MiB", true},
		{"a sound", `{"type":"audio","mimeType":"audio/wav","data":"AAAA"}`, "audio", true},
		{"a link", `{"type":"resource_link","uri":"file:///etc/passwd","name":"x"}`, "resource_link", true},
		{"nothing", `{"type":"text","text":""}`, "empty", true},
	} {
		_, err := Filter{Images: c.images}.Inbound(msg(t, blocksPrompt(c.blocks)), sid, nil)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %.200v", c.name, err)
		}
	}
}

// A command after an image is still a command.
func TestSlashCommandBesideAnImage(t *testing.T) {
	f := Filter{Images: true, NoSlashCommands: true}
	if _, err := f.Inbound(msg(t, blocksPrompt(image("image/png", pixel)+`,{"type":"text","text":"/plugin"}`)), sid, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("%v", err)
	}
}

func TestPromptTextLeavesImagesOut(t *testing.T) {
	var p PromptParams
	if err := json.Unmarshal([]byte(`{"prompt":[`+image("image/png", pixel)+`,{"type":"text","text":"/exit"}]}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.Text() != "/exit" {
		t.Fatalf("%q", p.Text())
	}
}

func TestIsPersonImage(t *testing.T) {
	for update, want := range map[string]bool{
		`{"sessionUpdate":"user_message_chunk","content":` + image("image/png", pixel) + `}`:  true,
		`{"sessionUpdate":"agent_message_chunk","content":` + image("image/png", pixel) + `}`: false,
		`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"x"}}`:         false,
	} {
		m, _ := acp.NewNotification(MethodUpdate, json.RawMessage(`{"update":`+update+`}`))
		var p struct {
			Update map[string]any `json:"update"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if got := IsPersonImage(p.Update); got != want {
			t.Errorf("%.80s: %v", update, got)
		}
	}
}
