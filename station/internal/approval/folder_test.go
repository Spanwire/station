package approval

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

var folder = Request{Kind: Folder, Text: "/Users/you/Repositories/foo"}

// The Touch ID dialog asks in full whether to start there and add the folder.
func TestFolderReason(t *testing.T) {
	want := `start a session in "/Users/you/Repositories/foo" and add it to this station's folders`
	if got := folder.Reason(); got != want {
		t.Fatalf("reason %q", got)
	}
}

// ApproveHere asks only Touch ID and never shows the app the request; its answer is the person's.
func TestApproveHereAsksOnlyTouchID(t *testing.T) {
	for _, yes := range []bool{true, false} {
		dl := &dialog{answer: make(chan bool, 1), can: true}
		h, d := newHeld(dl, true)
		dl.answer <- yes
		ok, err := h.ApproveHere(context.Background(), folder)
		if err != nil || ok != yes {
			t.Fatalf("answer %v %v, want %v", ok, err, yes)
		}
		select {
		case p := <-d.shown:
			t.Fatalf("the app was shown %+v", p)
		default:
		}
	}
}

// Without a Touch ID that can ask, ApproveHere fails closed, even with an app connected.
func TestApproveHereFailsClosed(t *testing.T) {
	for name, touch := range map[string]Approver{"none": nil, "can't now": &dialog{can: false}} {
		h, _ := newHeld(touch, true)
		if ok, err := h.ApproveHere(context.Background(), folder); ok || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v %v", name, ok, err)
		}
	}
}

// ApproveHere waits for its turn behind a held request's Touch ID dialog: one dialog at a time.
func TestApproveHereTakesItsTurn(t *testing.T) {
	dl := &dialog{answer: make(chan bool), can: true}
	h, d := newHeld(dl, true)
	first := approveAsync(h, send)
	<-d.shown
	for {
		dl.mu.Lock()
		open := dl.open
		dl.mu.Unlock()
		if open == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	out := make(chan result, 1)
	go func() {
		ok, err := h.ApproveHere(context.Background(), folder)
		out <- result{ok, err}
	}()
	time.Sleep(50 * time.Millisecond)
	dl.answer <- true
	<-first
	dl.answer <- true
	if r := <-out; !r.ok || r.err != nil {
		t.Fatalf("%+v", r)
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if dl.max != 1 {
		t.Fatalf("%d dialogs at once", dl.max)
	}
}

// The device-owner dialog refuses a reason too long to show in full, and off macOS there is none: both fail closed.
func TestDeviceOwnerFailsClosed(t *testing.T) {
	long := Request{Kind: Widen, Text: "/" + strings.Repeat("x", MaxReason)}
	if ok, err := (DeviceOwner{}).Approve(context.Background(), long); ok || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("too long: %v %v", ok, err)
	}
	if runtime.GOOS == "darwin" {
		t.Skip("this Mac would show its dialog")
	}
	if ok, err := (DeviceOwner{}).Approve(context.Background(), Request{Kind: Widen, Text: "/srv"}); ok || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no dialog: %v %v", ok, err)
	}
}

// The dialog for a second agent names it, and the station when it isn't the only one (ADR 0035).
func TestAgentReason(t *testing.T) {
	r := Request{Kind: Agent, Text: "Qwen Code (/opt/qwen), which sends their code to http://127.0.0.1:8090/v1 (model m)"}
	if got, want := r.Reason(), `let this station's sessions run "Qwen Code (/opt/qwen), which sends their code to http://127.0.0.1:8090/v1 (model m)"`; got != want {
		t.Fatalf("reason %q", got)
	}
	r.Station = "work"
	if got := r.Reason(); !strings.HasPrefix(got, "let station work's sessions run ") {
		t.Fatalf("reason %q", got)
	}
}
