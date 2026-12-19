package main

import (
	"bufio"
	"github.com/Spanwire/station/station/internal/relay"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// station mcp names its handle first, then carries stdin to the relay and the relay's answers to stdout.
func TestMCPCarriesStdioToTheRelay(t *testing.T) {
	dir, _ := os.MkdirTemp("", "mcp")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "relay.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		rd := bufio.NewReader(c)
		h, _ := rd.ReadString('\n')
		req, _ := rd.ReadString('\n')
		got <- h + req
		_, _ = io.WriteString(c, `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n")
	}()
	t.Setenv(relay.EnvSocket, path)
	t.Setenv(relay.EnvHandle, "abc123")
	inR, inW := io.Pipe()
	var out strings.Builder
	errc := make(chan error, 1)
	go func() { errc <- mcpCmd(inR, &out) }()
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	select {
	case g := <-got:
		if g != "abc123\n"+`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n" {
			t.Fatalf("%q", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing reached the relay")
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	inW.Close()
	if !strings.Contains(out.String(), `"result":{}`) {
		t.Fatalf("%q", out.String())
	}
	t.Setenv(relay.EnvHandle, "")
	if err := mcpCmd(strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("ran without a handle")
	}
}
