package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// What a session in a container writes as session files holds the station up neither by its size nor by its number, and
// an id that is none is never used as one.
func TestRunningInContainerIsBounded(t *testing.T) {
	dir := t.TempDir()
	write := func(pid int, id string, size int64) {
		data, _ := json.Marshal(SessionFile{SessionID: id, Entrypoint: "sdk-ts", StartedAtMs: time.Now().UnixMilli()})
		name := filepath.Join(dir, strconv.Itoa(pid)+".json")
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if size > 0 {
			_ = os.Truncate(name, size)
		}
	}
	const id = "c2f81e4a-9d63-4b07-a5e1-7f0b3c8d2e19"
	write(1, "../../../../etc/passwd", 0)
	write(2, id, 8<<30) // sparse
	at := time.Now()
	if s, ok := RunningInContainer(dir, time.Time{}); ok || time.Since(at) > time.Second {
		t.Errorf("%+v after %s", s, time.Since(at))
	}
	write(3, id, 0)
	if s, ok := RunningInContainer(dir, time.Time{}); !ok || s.SessionID != id {
		t.Errorf("%+v, %v", s, ok)
	}
}
