package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestReadToken(t *testing.T) {
	var out bytes.Buffer
	if tok, err := readToken("", "sta_env\n", nil, &out); err != nil || tok != "sta_env" || out.Len() != 0 {
		t.Fatalf("env: %q %v %q", tok, err, out.String())
	}
	if tok, err := readToken("-", "sta_env", strings.NewReader("sta_stdin\n"), &out); err != nil || tok != "sta_stdin" || out.Len() != 0 {
		t.Fatalf("stdin: %q %v", tok, err)
	}
	if _, err := readToken("-", "", strings.NewReader("\n"), &out); err == nil {
		t.Fatal("empty stdin accepted")
	}
	tok, err := readToken("sta_flag", "", nil, &out)
	if err != nil || tok != "sta_flag" || !strings.Contains(out.String(), "warning: a token on the command line") || strings.Contains(out.String(), "sta_flag") {
		t.Fatalf("flag: %q %v %q", tok, err, out.String())
	}
	if _, err := readToken("", "", nil, &out); err == nil || !strings.Contains(err.Error(), "STATION_TOKEN") {
		t.Fatalf("none: %v", err)
	}
}

func TestTrusted(t *testing.T) {
	home := t.TempDir()
	if !trusted(home, "/srv") {
		t.Fatal("no ~/.claude.json: assume trusted")
	}
	write := func(s string) {
		if err := writeFile(home+"/.claude.json", s); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"projects":{"/root/coordinator":{"hasTrustDialogAccepted":true},"/srv":{"hasTrustDialogAccepted":false}}}`)
	if !trusted(home, "/root/coordinator/work") || trusted(home, "/srv") || trusted(home, "/elsewhere") {
		t.Fatal("trust lookup")
	}
}

func writeFile(path, s string) error { return os.WriteFile(path, []byte(s), 0o600) }
