package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Spanwire/station/station/internal/proc"
)

// The session a driven process runs as is the one in the session file of that process or of one under it: the ACP
// adapter (50) runs Claude Code (100) as its child, and /clear changes the session it writes (ADR 0015).
func TestRunningAs(t *testing.T) {
	dir := t.TempDir()
	write := func(pid, body string) {
		if err := os.WriteFile(filepath.Join(dir, pid+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("100", `{"pid":100,"sessionId":"5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f","name":"devbox-5c"}`)
	write("200", `{"pid":200,"sessionId":"d1228030-0000-4000-8000-000000000000"}`)
	write("notes", `{}`)
	procs := proc.Table{100: 50, 50: 1, 200: 1}
	if f, ok := RunningAs(dir, procs, 50); !ok || f.SessionID != "5c1ea4ed-7a3b-4c2d-9e1f-0a6b2c3d4e5f" || f.Name != "devbox-5c" {
		t.Fatalf("under the adapter: %+v %v", f, ok)
	}
	if f, ok := RunningAs(dir, procs, 100); !ok || f.Pid != 100 {
		t.Fatalf("the process itself: %+v %v", f, ok)
	}
	if _, ok := RunningAs(dir, procs, 7); ok {
		t.Fatal("found a session for a process with none")
	}
	if _, ok := RunningAs(dir, procs, 0); ok {
		t.Fatal("found a session for no process")
	}
}

// Anything but idle is busy: a turn from Remote Control or the terminal, or a wait on a permission (#41).
func TestSessionFileBusy(t *testing.T) {
	for status, want := range map[string]bool{"busy": true, "waiting": true, "idle": false, "": false} {
		if got := (SessionFile{Status: status}).Busy(); got != want {
			t.Errorf("Busy() with status %q = %v", status, got)
		}
	}
}

// A session file that is gone or half-written tells nothing: no session, so no split (#41).
func TestRunningAsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	procs := proc.Table{100: 50, 50: 1}
	if _, ok := RunningAs(dir, procs, 50); ok {
		t.Fatal("found a session without a session file")
	}
	if err := os.WriteFile(filepath.Join(dir, "100.json"), []byte(`{"pid":100,"sessionId":"5c1ea4ed-7a3b`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, ok := RunningAs(dir, procs, 50); ok {
		t.Fatalf("found a session in a half-written file: %+v", f)
	}
}
