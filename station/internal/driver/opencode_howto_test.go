package driver

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// OpenCode is told how to run commands without waiting: the configuration names the file, and the station writes it,
// also over an older one (#176).
func TestOpenCodeHowTo(t *testing.T) {
	o := OpenCode{Model: "m", DataDir: t.TempDir()}
	cfg, _ := json.Marshal(openCodeConfig(o)["instructions"])
	if want, _ := json.Marshal([]string{o.howToPath()}); string(cfg) != string(want) {
		t.Fatalf("instructions %s, want %s", cfg, want)
	}
	for _, before := range []string{"", "older", openCodeHowTo} {
		if before != "" {
			if err := os.WriteFile(o.howToPath(), []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if env := o.startEnv(t.Context(), false); len(env) == 0 {
			t.Fatal("a start without an environment")
		}
		if got, err := os.ReadFile(o.howToPath()); err != nil || string(got) != openCodeHowTo {
			t.Fatalf("after %q: %v %q", before, err, got)
		}
	}
	for _, rule := range []string{"One command per call", "workdir", "by their name", "relative to the workdir", "--body-file", "--draft",
		"Work only in the folder your session started in", "git clone https://", "Never clone into a temporary folder", "npm ci"} {
		if !strings.Contains(openCodeHowTo, rule) {
			t.Errorf("it doesn't say %q", rule)
		}
	}
}
