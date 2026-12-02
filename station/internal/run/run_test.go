package run

import (
	"context"
	"strings"
	"testing"
)

func TestExec_PassesArgumentsUnchanged(t *testing.T) {
	arg := "it says \"$(date)\" fails;\nrm -rf / `x`"
	out, err := Exec{}.Run(context.Background(), Cmd{Name: "printf", Args: []string{"%s", arg}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != arg {
		t.Fatalf("got %q, want %q", out, arg)
	}
}

func TestExec_ErrorCarriesStderr(t *testing.T) {
	_, err := Exec{}.Run(context.Background(), Cmd{Name: "ls", Args: []string{"/does/not/exist"}})
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(Output(err), "/does/not/exist") {
		t.Fatalf("output %q does not name the path", Output(err))
	}
}
