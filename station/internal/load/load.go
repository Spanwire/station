// Package load measures how busy this machine is, and how long an agent's model server takes for one token
// (Spanwire #475, ADR 0038), so that Spanwire can start another task where there is room.
//
// A failed measurement is only a missing number: nothing here delays or fails a snapshot.
package load

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// Reader reads the machine's load.
type Reader struct {
	OS     string     // runtime.GOOS when empty
	Root   string     // where /proc and /sys are; "/" when empty (tests)
	Cores  func() int // the cores the process may run on: runtime.NumCPU when nil (it honours the CPU affinity)
	Runner run.Runner // for macOS's sysctl and vm_stat
	Now    func() time.Time
}

// Read measures the load: the 1-minute load average per core, and the share of memory a new program could use.
func (r Reader) Read(ctx context.Context) (*wire.Load, error) {
	goos := r.OS
	if goos == "" {
		goos = runtime.GOOS
	}
	var cpu, mem float64
	var err error
	switch goos {
	case "linux":
		cpu, mem, err = r.linux()
	case "darwin":
		cpu, mem, err = r.darwin(ctx)
	default:
		err = fmt.Errorf("no load to read on %s", goos)
	}
	if err != nil {
		return nil, err
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	return &wire.Load{CPU: round(cpu, 100), MemoryFree: round(clamp(mem), 1000), At: now().UTC().Format("2006-01-02T15:04:05.000Z")}, nil
}

func round(v, to float64) float64 { return math.Round(v*to) / to }

func clamp(v float64) float64 { return math.Max(0, math.Min(1, v)) }

func (r Reader) path(p string) string { return filepath.Join(r.Root, p) }

func (r Reader) read(p string) (string, error) {
	b, err := os.ReadFile(r.path(p))
	return strings.TrimSpace(string(b)), err
}

func (r Reader) linux() (cpu, mem float64, err error) {
	la, err := r.read("/proc/loadavg")
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(la)
	if len(f) == 0 {
		return 0, 0, errors.New("/proc/loadavg is empty")
	}
	avg, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, 0, fmt.Errorf("/proc/loadavg: %w", err)
	}
	total, avail, err := r.meminfo()
	if err != nil {
		return 0, 0, err
	}
	mem = avail / total
	if limit, used, ok := r.cgroupMemory(); ok && limit < total {
		mem = (limit - used) / limit
	}
	cores := float64(runtime.NumCPU())
	if r.Cores != nil {
		cores = float64(r.Cores())
	}
	if q := r.cgroupCPUs(); q > 0 && q < cores {
		cores = q
	}
	if cores < 0.1 {
		cores = 0.1
	}
	return avg / cores, mem, nil
}

// meminfo is the machine's memory and what a new program could use, in bytes.
func (r Reader) meminfo() (total, avail float64, err error) {
	b, err := os.ReadFile(r.path("/proc/meminfo"))
	if err != nil {
		return 0, 0, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		kb, err := strconv.ParseFloat(f[1], 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = kb * 1024
		case "MemAvailable:":
			avail = kb * 1024
		}
	}
	if total <= 0 || avail <= 0 {
		return 0, 0, errors.New("/proc/meminfo has no MemTotal and MemAvailable")
	}
	return total, avail, nil
}

// cgroupMemory is the memory limit of the container's cgroup, and what it uses of it without the page cache that
// can be dropped (the working set); ok is false where there is no limit (cgroup v2, then v1).
func (r Reader) cgroupMemory() (limit, used float64, ok bool) {
	for _, c := range []struct{ dir, max, cur, stat, inactive string }{
		{"/sys/fs/cgroup", "memory.max", "memory.current", "memory.stat", "inactive_file"},
		{"/sys/fs/cgroup/memory", "memory.limit_in_bytes", "memory.usage_in_bytes", "memory.stat", "total_inactive_file"},
	} {
		l, err1 := r.number(filepath.Join(c.dir, c.max))
		u, err2 := r.number(filepath.Join(c.dir, c.cur))
		if err1 != nil || err2 != nil || l <= 0 {
			continue
		}
		return l, math.Max(0, u-r.stat(filepath.Join(c.dir, c.stat), c.inactive)), true
	}
	return 0, 0, false
}

// cgroupCPUs is the CPU time the container may use, in cores; 0 where there is no limit.
func (r Reader) cgroupCPUs() float64 {
	if s, err := r.read("/sys/fs/cgroup/cpu.max"); err == nil { // "max 100000" or "<quota> <period>"
		if f := strings.Fields(s); len(f) == 2 && f[0] != "max" {
			q, err1 := strconv.ParseFloat(f[0], 64)
			p, err2 := strconv.ParseFloat(f[1], 64)
			if err1 == nil && err2 == nil && q > 0 && p > 0 {
				return q / p
			}
		}
		return 0
	}
	q, err1 := r.number("/sys/fs/cgroup/cpu/cpu.cfs_quota_us") // -1: none
	p, err2 := r.number("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
	if err1 != nil || err2 != nil || q <= 0 || p <= 0 {
		return 0
	}
	return q / p
}

// number reads a file of one number; "max" (no limit) and a limit as large as no limit are an error.
func (r Reader) number(p string) (float64, error) {
	s, err := r.read(p)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	if v >= 1<<62 { // cgroup v1 says 9223372036854771712 for none
		return 0, errors.New("no limit")
	}
	return v, nil
}

// stat is the value of key in a "key value" file, 0 when it is not there.
func (r Reader) stat(p, key string) float64 {
	b, err := os.ReadFile(r.path(p))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == key {
			v, _ := strconv.ParseFloat(f[1], 64)
			return v
		}
	}
	return 0
}

// darwin reads the load average, the cores and the memory with sysctl, and the pages the system can reclaim
// (free, inactive and speculative) with vm_stat. No cgo.
func (r Reader) darwin(ctx context.Context) (cpu, mem float64, err error) {
	runner := r.Runner
	if runner == nil {
		runner = run.Exec{}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := runner.Run(ctx, run.Cmd{Name: "/usr/sbin/sysctl", Args: []string{"-n", "vm.loadavg", "hw.logicalcpu", "hw.memsize"}})
	if err != nil {
		return 0, 0, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 3 {
		return 0, 0, errors.New("sysctl answered less than asked")
	}
	f := strings.Fields(strings.Trim(lines[0], "{} \t")) // "{ 1.23 1.50 1.60 }"
	if len(f) == 0 {
		return 0, 0, errors.New("sysctl vm.loadavg is empty")
	}
	avg, err1 := strconv.ParseFloat(f[0], 64)
	cores, err2 := strconv.ParseFloat(strings.TrimSpace(lines[1]), 64)
	memsize, err3 := strconv.ParseFloat(strings.TrimSpace(lines[2]), 64)
	if err := errors.Join(err1, err2, err3); err != nil || cores <= 0 || memsize <= 0 {
		return 0, 0, errors.New("sysctl answered numbers that can't be read")
	}
	out, err = runner.Run(ctx, run.Cmd{Name: "/usr/bin/vm_stat"})
	if err != nil {
		return 0, 0, err
	}
	reclaim, err := reclaimable(string(out))
	if err != nil {
		return 0, 0, err
	}
	return avg / cores, reclaim / memsize, nil
}

// reclaimable is the bytes of free, inactive and speculative pages in vm_stat's output.
func reclaimable(s string) (float64, error) {
	var page, pages float64
	for _, l := range strings.Split(s, "\n") {
		switch {
		case strings.Contains(l, "page size of"):
			for _, w := range strings.Fields(l) {
				if v, err := strconv.ParseFloat(w, 64); err == nil {
					page = v
				}
			}
		case strings.HasPrefix(l, "Pages free:"), strings.HasPrefix(l, "Pages inactive:"), strings.HasPrefix(l, "Pages speculative:"):
			v, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(l[strings.Index(l, ":")+1:]), "."), 64)
			if err != nil {
				return 0, fmt.Errorf("vm_stat: %w", err)
			}
			pages += v
		}
	}
	if page <= 0 {
		return 0, errors.New("vm_stat gave no page size")
	}
	return pages * page, nil
}
