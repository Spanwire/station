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

func TestExec_AddsEnv(t *testing.T) {
	t.Setenv("STATION_TEST_KEEP", "kept")
	t.Setenv("STATION_TEST_SET", "old")
	out, err := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", `printf '%s %s' "$STATION_TEST_KEEP" "$STATION_TEST_SET"`}, Env: []string{"STATION_TEST_SET=new"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "kept new" {
		t.Fatalf("got %q", out)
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

// Review Focus 2: a 20 kB text with quotes, $(…) and newlines reaches the program unchanged, as one argument.
func TestExec_PassesALongTextUnchanged(t *testing.T) {
	arg := strings.Repeat("say \"$(date)\" 'x' `y` \\ ;\n", MaxText/len("say \"$(date)\" 'x' `y` \\ ;\n"))
	if err := CheckText("the first request", arg); err != nil {
		t.Fatal(err)
	}
	out, err := Exec{}.Run(context.Background(), Cmd{Name: "printf", Args: []string{"%s", arg}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != arg {
		t.Fatalf("the text changed on its way (%d bytes in, %d out)", len(arg), len(out))
	}
}

func TestCheckText(t *testing.T) {
	if err := CheckText("the message", strings.Repeat("ä", MaxText)); err != nil {
		t.Fatalf("%d characters refused: %v", MaxText, err)
	}
	err := CheckText("the message", strings.Repeat("a", MaxText+1))
	if err == nil || err.Error() != "the message has 20001 characters; the most a station passes on is 20000" {
		t.Fatalf("got %v", err)
	}
	if CheckText("the message", "a\x00b") == nil {
		t.Fatal("NUL accepted")
	}
}

func TestExec_Combined(t *testing.T) {
	out, err := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo out; echo err >&2"}, Combined: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "out\nerr\n" {
		t.Fatalf("got %q", out)
	}
}
