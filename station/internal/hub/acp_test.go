package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// Spanwire's ACP messages come as acp events (protocol 12): each JSON object is handed on, anything else is dropped,
// and a presence-only station takes none.
func TestStreamACP(t *testing.T) {
	for _, boundary := range []wire.Boundary{"", wire.PresenceOnly} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: acp\ndata: not json\n\n")
			fmt.Fprint(w, `event: acp`+"\n"+`data: {"jsonrpc":"2.0","id":"sw-1","method":"session/prompt","params":{}}`+"\n\n")
			sendCommand(w, `{"id":"c1","action":"refresh"}`)
			<-r.Context().Done()
		}))
		var mu sync.Mutex
		var got []string
		var commands int
		logs := &syncBuffer{}
		c := client(srv.URL, logs)
		c.Boundary = boundary
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			onCommand := func(wire.Command) {
				mu.Lock()
				defer mu.Unlock()
				commands++
			}
			_ = c.Stream(ctx, nil, onCommand, func(m json.RawMessage) {
				mu.Lock()
				got = append(got, string(m))
				mu.Unlock()
			})
		}()
		if boundary == "" {
			waitFor(t, "the command after the acp events", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return commands == 1
			})
		} else {
			waitFor(t, "the refusal", func() bool { return strings.Contains(logs.String(), "refused an ACP message") })
		}
		cancel()
		<-done
		srv.Close()
		mu.Lock()
		if boundary == "" && (len(got) != 1 || !strings.Contains(got[0], `"sw-1"`)) {
			t.Fatalf("connected: got %v", got)
		}
		if boundary == wire.PresenceOnly && len(got) != 0 {
			t.Fatalf("presence-only: got %v", got)
		}
		mu.Unlock()
	}
}

// PostMessages posts a plain array, as many posts as MaxPostMessages and MaxPostBytes ask for, in order.
func TestPostMessagesSplits(t *testing.T) {
	var mu sync.Mutex
	var posts [][]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []json.RawMessage
		if r.URL.Path != wire.PathACP || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Errorf("%s: not an array", r.URL.Path)
		}
		mu.Lock()
		posts = append(posts, body)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := client(srv.URL, io.Discard)
	small := make([]json.RawMessage, wire.MaxPostMessages+1)
	for i := range small {
		small[i] = json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))
	}
	big := json.RawMessage(`"` + strings.Repeat("x", 3<<20) + `"`)
	type splitCase struct {
		messages []json.RawMessage
		sizes    []int
	}
	cases := []splitCase{
		{small, []int{wire.MaxPostMessages, 1}},
		{[]json.RawMessage{big, big, big}, []int{2, 1}},
		{nil, []int{0}},
	}
	for _, tc := range cases {
		posts = nil
		if err := c.PostMessages(context.Background(), tc.messages); err != nil {
			t.Fatal(err)
		}
		var sizes []int
		for _, p := range posts {
			sizes = append(sizes, len(p))
		}
		if fmt.Sprint(sizes) != fmt.Sprint(tc.sizes) {
			t.Fatalf("posts of %v, want %v", sizes, tc.sizes)
		}
	}
}

// The hub's command stream refuses what is the local door's only (protocol 12, ADR 0027): acp, history, replay, a
// driven start, approve and refuse are answered "refused: …" and never handed on; a background start is.
func TestStreamRefusesDoorOnly(t *testing.T) {
	var mu sync.Mutex
	results := map[string]wire.Result{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, wire.PathResults); ok {
			var res wire.Result
			_ = json.NewDecoder(r.Body).Decode(&res)
			mu.Lock()
			results[id] = res
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sendCommand(w, `{"id":"a1","action":"acp","args":{"sessionId":"s","message":{}}}`)
		sendCommand(w, `{"id":"h1","action":"history","args":{"sessionId":"s"}}`)
		sendCommand(w, `{"id":"r1","action":"replay","args":{"sessionId":"s","afterSeq":0}}`)
		sendCommand(w, `{"id":"d1","action":"start","args":{"driven":true,"mode":"default"}}`)
		sendCommand(w, `{"id":"p1","action":"approve","args":{}}`)
		sendCommand(w, `{"id":"p2","action":"refuse","args":{}}`)
		sendCommand(w, `{"id":"u1","action":"some_new_door_action","args":{}}`)
		sendCommand(w, `{"id":"b1","action":"start","args":{"prompt":"p"}}`)
		sendCommand(w, `{"id":"b2","action":"start","args":{"prompt":"p","driven":false}}`)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := client(srv.URL, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	var got []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.Stream(ctx, nil, func(cmd wire.Command) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, cmd.ID)
		}, nil)
	}()
	refused := []string{"a1", "h1", "r1", "d1", "p1", "p2", "u1"}
	waitFor(t, "the refusals", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(results) == len(refused) && len(got) == 2
	})
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, ",") != "b1,b2" {
		t.Fatalf("handed on %v", got)
	}
	for _, id := range refused {
		if r := results[id]; r.OK || !strings.HasPrefix(r.Error, "refused: ") {
			t.Errorf("%s: %+v", id, r)
		}
	}
}
