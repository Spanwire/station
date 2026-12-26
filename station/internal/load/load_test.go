package load

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/run/runtest"
)

var at = time.Date(2026, 12, 5, 9, 20, 0, 0, time.UTC)

func put(t *testing.T, root, name, text string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func linux(t *testing.T) (Reader, string) {
	root := t.TempDir()
	put(t, root, "proc/loadavg", "4.00 3.00 2.00 1/200 999\n")
	put(t, root, "proc/meminfo", "MemTotal: 16000000 kB\nMemFree: 100 kB\nMemAvailable: 8000000 kB\n")
	return Reader{OS: "linux", Root: root, Cores: func() int { return 8 }, Now: func() time.Time { return at }}, root
}

func TestLinuxHost(t *testing.T) {
	r, _ := linux(t)
	l, err := r.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.CPU != 0.5 || l.MemoryFree != 0.5 || l.At != "2026-12-05T09:20:00.000Z" {
		t.Fatalf("%+v", l)
	}
}

// In a container the cgroup's limits count: its memory (without the cache that can be dropped) and its cores.
func TestLinuxContainerLimits(t *testing.T) {
	r, root := linux(t)
	put(t, root, "sys/fs/cgroup/memory.max", "4294967296\n") // 4 GiB
	put(t, root, "sys/fs/cgroup/memory.current", "3221225472\n")
	put(t, root, "sys/fs/cgroup/memory.stat", "anon 1\ninactive_file 2147483648\n")
	put(t, root, "sys/fs/cgroup/cpu.max", "200000 100000\n") // 2 cores
	l, err := r.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.CPU != 2 || l.MemoryFree != 0.75 { // 4.0/2 cores; (4-(3-2))/4 GiB
		t.Fatalf("%+v", l)
	}
}

func TestLinuxCgroupWithoutLimitsIsTheHost(t *testing.T) {
	r, root := linux(t)
	put(t, root, "sys/fs/cgroup/memory.max", "max\n")
	put(t, root, "sys/fs/cgroup/memory.current", "1\n")
	put(t, root, "sys/fs/cgroup/cpu.max", "max 100000\n")
	l, err := r.Read(context.Background())
	if err != nil || l.CPU != 0.5 || l.MemoryFree != 0.5 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestLinuxCgroupV1(t *testing.T) {
	r, root := linux(t)
	put(t, root, "sys/fs/cgroup/memory/memory.limit_in_bytes", "1073741824\n")
	put(t, root, "sys/fs/cgroup/memory/memory.usage_in_bytes", "268435456\n")
	put(t, root, "sys/fs/cgroup/cpu/cpu.cfs_quota_us", "400000\n")
	put(t, root, "sys/fs/cgroup/cpu/cpu.cfs_period_us", "100000\n")
	l, err := r.Read(context.Background())
	if err != nil || l.CPU != 1 || l.MemoryFree != 0.75 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestLinuxUnreadable(t *testing.T) {
	if _, err := (Reader{OS: "linux", Root: t.TempDir()}).Read(context.Background()); err == nil {
		t.Fatal("no /proc and no load")
	}
	if _, err := (Reader{OS: "plan9"}).Read(context.Background()); err == nil {
		t.Fatal("no load on an unknown system")
	}
}

// darwin is a Mac whose kern.memorystatus_level reads level.
func darwin(level string) *runtest.Fake {
	return &runtest.Fake{Replies: map[string]runtest.Reply{
		"/usr/sbin/sysctl -n vm.loadavg hw.logicalcpu kern.memorystatus_level": {Out: "{ 2.00 1.50 1.00 }\n10\n" + level + "\n"},
	}}
}

func TestDarwin(t *testing.T) {
	l, err := Reader{OS: "darwin", Runner: darwin("26"), Now: func() time.Time { return at }}.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.CPU != 0.2 || l.MemoryFree != 0.26 {
		t.Fatalf("%+v", l)
	}
	if _, err := (Reader{OS: "darwin", Runner: &runtest.Fake{}}).Read(context.Background()); err == nil {
		t.Fatal("sysctl failed and there is a load")
	}
	var _ run.Runner = &runtest.Fake{}
}

func TestDarwinMemoryLevel(t *testing.T) {
	for level, want := range map[string]float64{"0": 0, "100": 1} {
		l, err := Reader{OS: "darwin", Runner: darwin(level)}.Read(context.Background())
		if err != nil || l.MemoryFree != want {
			t.Errorf("%s: %+v %v", level, l, err)
		}
	}
	for _, level := range []string{"many", "NaN", "101", "-1"} {
		_, err := Reader{OS: "darwin", Runner: darwin(level)}.Read(context.Background())
		if err == nil || !strings.Contains(err.Error(), "kern.memorystatus_level") || !strings.Contains(err.Error(), level) {
			t.Errorf("%s: %v", level, err)
		}
	}
}
