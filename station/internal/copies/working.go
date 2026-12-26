package copies

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/Spanwire/station/station/internal/run"
)

// workingIn lists the folders the machine's processes work in, as far as the station's user may see: /proc on Linux,
// lsof elsewhere.
func workingIn(ctx context.Context, goos string, r run.Runner) ([]string, error) {
	if goos == "linux" {
		links, err := filepath.Glob("/proc/[0-9]*/cwd")
		if err != nil {
			return nil, err
		}
		if len(links) == 0 {
			return nil, os.ErrNotExist
		}
		var out []string
		for _, l := range links {
			if dir, err := os.Readlink(l); err == nil {
				out = append(out, dir)
			}
		}
		return out, nil
	}
	data, err := r.Run(ctx, run.Cmd{Name: "lsof", Args: []string{"-w", "-n", "-P", "-d", "cwd", "-F", "n"}})
	out := cwdsOf(string(data))
	if len(out) == 0 && err != nil { // lsof exits 1 when it couldn't look at every process
		return nil, err
	}
	return out, nil
}

// cwdsOf reads lsof's field output: a line n<folder> for each process.
func cwdsOf(out string) []string {
	var dirs []string
	for _, line := range strings.Split(out, "\n") {
		if dir, ok := strings.CutPrefix(line, "n/"); ok {
			dirs = append(dirs, "/"+dir)
		}
	}
	return dirs
}
