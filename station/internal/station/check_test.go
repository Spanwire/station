package station

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

func TestWaitUntil(t *testing.T) {
	n := 0
	if err := waitUntil(context.Background(), func() (bool, error) { n++; return n == 2, nil }); err != nil || n != 2 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	boom := errors.New("boom")
	if err := waitUntil(context.Background(), func() (bool, error) { return false, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	old := CheckTimeout
	CheckTimeout = 50 * time.Millisecond
	defer func() { CheckTimeout = old }()
	if err := waitUntil(context.Background(), func() (bool, error) { return false, nil }); err == nil || !strings.Contains(err.Error(), "not within") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckPosterKeepsEachSessionsMessages(t *testing.T) {
	p := &checkPoster{}
	_ = p.PostACP(context.Background(), wire.ACPBatch{Messages: []wire.ACPItem{
		{SessionID: "a", Message: []byte(`{"id":"check-1","result":{"stopReason":"end_turn"}}`)},
	}})
	if !p.has("a", `"id":"check-1"`) || p.has("b", `"id":"check-1"`) || p.has("a", "agent_message_chunk") {
		t.Fatal("has answers wrongly")
	}
}

func TestCheckPromptAsksForOneWord(t *testing.T) {
	if s := checkPrompt("two"); !strings.HasSuffix(s, ": two") || !strings.Contains(s, "no tools") {
		t.Fatal(s)
	}
}
