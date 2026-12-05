package acprunner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

func TestEnsureSkipsInstalledVersion(t *testing.T) {
	dir := t.TempDir()
	fake := &runtest.Fake{Func: func(c run.Cmd) (runtest.Reply, bool) {
		switch {
		case c.Name == "/opt/node/bin/node" && len(c.Args) == 1 && c.Args[0] == "--version":
			return runtest.Reply{Out: "v22.3.0\n"}, true
		case c.Name == "/opt/node/bin/npm":
			// npm installs: write the package.json it would
			pkg := filepath.Join(dir, "node_modules", AdapterPackage)
			_ = os.MkdirAll(filepath.Join(pkg, "dist"), 0o755)
			_ = os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"version":"`+AdapterVersion+`"}`), 0o644)
			_ = os.WriteFile(filepath.Join(pkg, "dist", "index.js"), nil, 0o644)
			return runtest.Reply{}, true
		}
		return runtest.Reply{}, false
	}}
	entry, err := Ensure(context.Background(), fake, "/opt/node/bin/node", dir)
	if err != nil {
		t.Fatal(err)
	}
	if entry != filepath.Join(dir, "node_modules", AdapterPackage, "dist", "index.js") || len(fake.Called("/opt/node/bin/npm")) != 1 {
		t.Fatalf("entry %s, calls %v", entry, fake.Calls)
	}
	npm := fake.Called("/opt/node/bin/npm")[0]
	if strings.Join(npm.Args, " ") != "install --prefix "+dir+" --no-audit --no-fund --omit=dev "+AdapterPackage+"@"+AdapterVersion {
		t.Fatalf("npm %v", npm.Args)
	}
	if _, err := Ensure(context.Background(), fake, "/opt/node/bin/node", dir); err != nil {
		t.Fatal(err)
	}
	if len(fake.Called("/opt/node/bin/npm")) != 1 {
		t.Fatal("installed again although the version matches")
	}

	old := &runtest.Fake{Replies: map[string]runtest.Reply{"/usr/bin/node --version": {Out: "v18.19.0\n"}}}
	if _, err := Ensure(context.Background(), old, "/usr/bin/node", t.TempDir()); err == nil || !strings.Contains(err.Error(), "22") {
		t.Fatalf("node 18: %v", err)
	}
	if _, err := Ensure(context.Background(), old, "", t.TempDir()); err == nil {
		t.Fatal("no node, no error")
	}
}
