package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	t.Setenv("SPANWIRE_TEST_KEEP", "kept")
	t.Setenv("SPANWIRE_TEST_SET", "old")
	out, err := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", `printf '%s %s' "$SPANWIRE_TEST_KEEP" "$SPANWIRE_TEST_SET"`}, Env: []string{"SPANWIRE_TEST_SET=new"}})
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

// With a Log, a program writes to the file itself, and a context that ends takes what it started with it.
func TestRunLogged(t *testing.T) {
	dir := t.TempDir()
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	out, err := (Exec{}).Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo out; echo err >&2"}, Log: log})
	if got, _ := os.ReadFile(log.Name()); err != nil || len(out) != 0 || string(got) != "out\nerr\n" {
		t.Fatalf("%v, returned %q, wrote %q", err, out, got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err = (Exec{}).Run(ctx, Cmd{Name: "sh", Args: []string{"-c", "trap '' TERM; sh -c 'sleep 2; echo late'"}, Log: log, Grace: 100 * time.Millisecond})
	if err == nil || time.Since(began) > 1500*time.Millisecond {
		t.Fatalf("%v after %s", err, time.Since(began))
	}
	time.Sleep(2200*time.Millisecond - time.Since(began) + 300*time.Millisecond)
	if got, _ := os.ReadFile(log.Name()); strings.Contains(string(got), "late") {
		t.Fatal("what the program started went on")
	}
	if _, err := (Exec{}).Run(ctx, Cmd{Name: filepath.Join(dir, "none"), Log: log}); err == nil {
		t.Fatal("a program that isn't there ran")
	}
}
