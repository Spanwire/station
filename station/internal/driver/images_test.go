package driver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// imagePrompt is a prompt of a text and an image whose data is n letters long.
func imagePrompt(id, rid, text string, n int) acp.Message {
	m, _ := acp.NewRequest(json.RawMessage(`"`+rid+`"`), agent.MethodPrompt, map[string]any{"sessionId": id, "prompt": []map[string]string{
		{"type": "text", "text": text}, {"type": "image", "mimeType": "image/png", "data": strings.Repeat("A", n)}}})
	return m
}

func takesImages(f *fixture, t *testing.T, id string) bool {
	c := f.session(t, id).PromptCapabilities
	return c != nil && c.Image
}

// The agent gets the image as it came, and the page sees it again as a chunk of the person's message of its own,
// whole, however large, with the prompt's id.
func TestPromptWithAnImage(t *testing.T) {
	f := setup(t, fakeagent.Script{Images: true}, false)
	id := f.start(t, "")
	if !takesImages(f, t, id) {
		t.Fatal("the snapshot doesn't say that the agent takes images")
	}
	f.send(t, id, imagePrompt(id, "sw-1", "what is this?", 2_000_000))
	waitFor(t, "the echo", f.post.has("echo: what is this?"))
	log, _ := os.ReadFile(f.log)
	block := `{"type":"image","mimeType":"image/png","data":"` + strings.Repeat("A", 2_000_000) + `"}`
	if !strings.Contains(string(log), block) {
		t.Fatal("the agent didn't get the image as it came")
	}
	if _, ok := f.post.find(`"user_message_chunk"`, `"what is this?"`, `"sw-1"`); !ok {
		t.Fatal("no chunk with the text")
	}
	if _, ok := f.post.find(`"user_message_chunk"`, strings.Repeat("A", 2_000_000)+`"`, `"image/png"`, `"sw-1"`); !ok {
		t.Fatal("no chunk with the whole image")
	}
}

func TestAnAgentWithoutImagesRefusesOne(t *testing.T) {
	f := setup(t, fakeagent.Script{}, false)
	id := f.start(t, "")
	if takesImages(f, t, id) {
		t.Fatal("the snapshot says the agent takes images")
	}
	for _, state := range []string{"running", "stopped"} {
		raw, _ := imagePrompt(id, "sw-1", "what is this?", 4).Marshal()
		err := f.d.Send(context.Background(), id, raw)
		if err == nil || !strings.Contains(err.Error(), "takes no images") {
			t.Fatalf("%s: %v", state, err)
		}
		if err := f.d.Stop(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	if s := f.session(t, id); s.Status != "stopped" {
		t.Fatalf("a refused image resumed the session: %s", s.Status)
	}
}

// A prompt whose turn the process's end cut off goes again with its image, to the session a next image prompt
// resumed: a stopped session is known to take images.
func TestImageIsSentAgainAfterTheProcessEnded(t *testing.T) {
	f := setup(t, fakeagent.Script{Images: true, Prompts: map[string][]fakeagent.Step{"slow": {{Sleep: 10000}}}}, false)
	id := f.start(t, "")
	f.send(t, id, imagePrompt(id, "sw-1", "slow", 8))
	infos, _ := f.sp.List(context.Background())
	for _, p := range infos {
		if p.Running {
			_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
		}
	}
	waitFor(t, "stopped", func() bool { return f.session(t, id).Status == "stopped" })
	if !takesImages(f, t, id) {
		t.Fatal("a stopped session no longer says that it takes images")
	}
	f.send(t, id, imagePrompt(id, "sw-2", "after", 12))
	waitFor(t, "the echo", f.post.has("echo: after"))
	log, _ := os.ReadFile(f.log)
	resumed := string(log)[strings.Index(string(log), `"session/resume"`):]
	again, after := strings.Index(resumed, `"data":"AAAAAAAA"`), strings.Index(resumed, `"data":"AAAAAAAAAAAA"`)
	if again < 0 || after < again {
		t.Fatalf("the image sent again at %d, the next at %d", again, after)
	}
}

// The replay ring holds a session's last messages up to KeepBytes, so images don't fill the station's memory.
func TestRingIsBoundedByBytes(t *testing.T) {
	keep := KeepBytes
	KeepBytes = 50_000
	defer func() { KeepBytes = keep }()
	f := setup(t, fakeagent.Script{Images: true}, false)
	id := f.start(t, "")
	for _, rid := range []string{"sw-1", "sw-2", "sw-3"} {
		f.send(t, id, imagePrompt(id, rid, rid, 20_000))
		waitFor(t, "the turn's end", f.post.has(`"id":"`+rid+`"`, "stopReason"))
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	size, last := 0, int64(0)
	for _, it := range f.d.live[id].ring {
		size += len(it.Message)
		last = it.Seq
	}
	if size > KeepBytes || last != f.d.live[id].seq {
		t.Fatalf("%d bytes up to seq %d of %d", size, last, f.d.live[id].seq)
	}
}
