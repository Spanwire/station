package hub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// A batch Spanwire refuses for what it holds (400) is a permanent error: posting it again changes nothing.
func TestPostACPRefusedIsPermanent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "message too large", http.StatusBadRequest)
	}))
	defer srv.Close()
	err := client(srv.URL, &syncBuffer{}).PostACP(context.Background(), wire.ACPBatch{})
	var p interface{ Permanent() bool }
	if !errors.As(err, &p) || !p.Permanent() || !strings.Contains(err.Error(), "message too large") {
		t.Fatalf("%v", err)
	}
}
