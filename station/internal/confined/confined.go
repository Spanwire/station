// Package confined opens files the station reads. A file below a session's volume (ADR 0065) was written by the session,
// which may have put a link, a pipe or an endless file in its place: such a file is opened only when it is a regular
// one, of at most MaxSize, that lies in the volume itself, wherever a link points. Every other file opens as with os.
package confined

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// VolumePrefix begins the name of every session's volume; 32 hex digits follow.
const VolumePrefix = "spanwire-session-"

// MaxSize is the largest file of a volume the station opens: it reads transcripts' lines whole.
const MaxSize = 256 << 20

var volumeRe = regexp.MustCompile(`^(.*/` + VolumePrefix + `[0-9a-f]{32}/_data)/(.+)$`)

// Volume is the root of the session's volume p lies in, and p below it; ok is false for a path in none.
func Volume(p string) (root, rel string, ok bool) {
	m := volumeRe.FindStringSubmatch(filepath.Clean(p))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Open opens the file at p for reading.
func Open(p string) (*os.File, error) {
	root, rel, ok := Volume(p)
	if !ok {
		return os.Open(p)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a pipe must not hold the station up
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", p)
	}
	if err == nil && info.Size() > MaxSize {
		err = fmt.Errorf("%s has %d bytes; the most the station reads of a session's volume is %d", p, info.Size(), MaxSize)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Stat is os.Stat of the file at p.
func Stat(p string) (fs.FileInfo, error) {
	root, rel, ok := Volume(p)
	if !ok {
		return os.Stat(p)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Stat(rel)
}

// Glob are the files of dir whose names match pattern, which names no folder; none for a folder that isn't there.
func Glob(dir, pattern string) []string {
	root, rel, ok := Volume(dir)
	if !ok {
		found, _ := filepath.Glob(filepath.Join(dir, pattern))
		return found
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer r.Close()
	d, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	defer d.Close()
	names, _ := d.Readdirnames(maxNames)
	var found []string
	for _, n := range names {
		if ok, _ := path.Match(pattern, n); ok && !strings.Contains(n, "/") {
			found = append(found, filepath.Join(dir, n))
		}
	}
	return found
}

// maxNames is the most entries of one folder in a volume the station looks at.
const maxNames = 10_000
