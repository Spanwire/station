package shell

import (
	"os/exec"
	"testing"
)

func TestQuote(t *testing.T) {
	for _, s := range []string{"", "plain", "it's", `$(false) "x" ; |`, "two\nlines", `back\slash`} {
		got, err := exec.Command("sh", "-c", "printf %s "+Quote(s)).Output()
		if err != nil || string(got) != s {
			t.Errorf("%q came out as %q (%v)", s, got, err)
		}
	}
}
