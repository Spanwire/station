package door

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
)

// An app that connects while requests are held and settled gets hello and the sessions first, then each held request
// once and before its outcome, and no outcome of one it never saw (review of station #75).
func TestAConnectingAppSeesHeldRequestsInOrder(t *testing.T) {
	held := &approval.Held{}
	s, path := open(t, signedPeer{}, &recorder{}, io.Discard, func(s *Server) {
		s.Approvals = held
		held.Show, held.Settle, held.CanApp = s.ShowPending, s.ShowSettled, s.CanApprove
	})
	first := dial(t, path) // an app that can approve, so requests are held
	first.frame(t)
	first.frame(t)
	waitApprover(t, s, true)
	go func() { // drain the first app
		for {
			if _, err := first.r.ReadBytes('\n'); err != nil {
				return
			}
		}
	}()
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				c, cancel := context.WithTimeout(ctx, time.Millisecond)
				_, _ = held.Approve(c, approval.Request{Agent: "apple", Session: "8b0c6f2e-4d1a-4c3b-9e7f-2a5d1c0b9e84", Kind: approval.Send, To: []string{"cqse"}, Text: "hi"})
				cancel()
			}
		}()
	}
	defer func() {
		stop()
		wg.Wait()
	}()
	for range 20 {
		app := dial(t, path)
		if f := app.frame(t); f["type"] != "hello" {
			t.Fatalf("first frame %v", f)
		}
		if f := app.frame(t); f["type"] != "sessions" {
			t.Fatalf("second frame %v", f)
		}
		seen := map[any]bool{}
		for range 30 {
			f := app.frame(t)
			switch f["type"] {
			case "pending":
				if seen[f["id"]] {
					t.Fatalf("pending twice: %v", f["id"])
				}
				seen[f["id"]] = true
			case "settled":
				if !seen[f["id"]] {
					t.Fatalf("settled before its pending: %v", f["id"])
				}
			}
		}
		_ = app.c.Close()
	}
}
