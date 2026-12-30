package copies

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Spanwire/station/station/internal/wire"
)

// taskFolder is a folder the station made for the session's task, as the driver makes one.
func (w *world) taskFolder(name string) string {
	w.t.Helper()
	dir := filepath.Join(w.root, "spanwire-tasks", name)
	mkdir(w.t, dir)
	w.k.TaskFolder(sess, dir)
	w.sessions[0].Cwd = dir
	w.saw()
	return dir
}

// A task's folder goes once its clone went, also after a restart; the folder that holds all of them stays (ADR 0063).
func TestATaskFolderGoesAfterItsClone(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("2026-12-30-0a1b2c3d")
	w.ran(sess, dir, "git clone -q "+w.remote+" app")
	w.open() // what the station noted holds over a restart
	w.saw()
	w.finish()
	w.gone(filepath.Join(dir, "app"))
	w.gone(dir)
	w.stays(filepath.Join(w.root, "spanwire-tasks"), "")
	if r := w.k.Report(); len(r.Waiting) != 0 || len(r.Kept) != 0 {
		t.Errorf("report %+v", r)
	}
}

// A task's session that made no copy is waited for, and its empty folder goes.
func TestAnEmptyTaskFolderGoes(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("empty")
	write(t, filepath.Join(dir, ".DS_Store"), "x")
	w.stop()
	if r := w.k.Report(); !slices.Equal(r.Waiting, []string{sess}) {
		t.Fatalf("waiting %v, want the task's session", r.Waiting)
	}
	w.k.Finish([]string{sess})
	w.after += Grace + 1e9
	w.sweep()
	w.gone(dir)
}

// A folder that was removed and made again for a resumed session is noted again, in place of what was noted of the
// removed one, and goes again.
func TestATaskFolderMadeAgainGoesAgain(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("again")
	if err := os.Rename(dir, dir+"-gone"); err != nil { // kept elsewhere, so the new folder is another one
		t.Fatal(err)
	}
	w.taskFolder("again")
	w.finish()
	w.gone(dir)
}

// A clone the session's tool calls didn't show is the session's too, since the folder is its own: it goes by the rules.
func TestATaskFolderTakesTheClonesItsCallsDidntShow(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("unseen")
	w.sh(dir, "git clone -q "+w.remote+" app && git clone -q "+w.remote+" other")
	w.finish()
	w.gone(filepath.Join(dir, "app"))
	w.gone(filepath.Join(dir, "other"))
	w.gone(dir)
}

// Whatever lies in a task's folder outside a copy that went keeps the folder, untouched.
func TestATaskFolderKeepsWhatIsInNoCopy(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("notes")
	w.ran(sess, dir, "git clone -q "+w.remote+" app")
	write(t, filepath.Join(dir, "notes.md"), "only here")
	w.sh(dir, "git init -q scratch")
	w.finish()
	w.gone(filepath.Join(dir, "app"))
	w.stays(dir, wire.StaysUncommitted)
	if data, err := os.ReadFile(filepath.Join(dir, "notes.md")); err != nil || string(data) != "only here" {
		t.Errorf("notes.md: %q %v", data, err)
	}
	w.stays(filepath.Join(dir, "scratch", ".git"), "")
}

// Unpushed work keeps its clone, and so its folder; a clone that may go still goes.
func TestATaskFolderStaysWithUnpushedWork(t *testing.T) {
	w := newWorld(t)
	dir := w.taskFolder("unpushed")
	app := filepath.Join(dir, "app")
	w.ran(sess, dir, "git clone -q "+w.remote+" app && git clone -q "+w.remote+" done")
	w.sh(app, "git switch -q -c work && echo b > b.txt && git add b.txt && git commit -qm two")
	w.finish()
	w.stays(app, wire.StaysUnpushed)
	w.gone(filepath.Join(dir, "done"))
	w.stays(dir, "")
	for _, k := range w.k.Report().Kept {
		if k.Path == dir {
			t.Errorf("the folder is named besides its clone: %+v", k)
		}
	}
	w.sh(app, "git push -q origin work")
	w.k.tried = map[string]bool{}
	w.sweep()
	w.gone(app)
	w.gone(dir)
}

// With keep, or with Spanwire not saying the session is finished, the folder stays; one another session works in
// is never touched.
func TestATaskFolderStaysWhenItIsNotToGo(t *testing.T) {
	w := newWorld(t)
	w.mode = wire.CopiesKeep
	dir := w.taskFolder("kept")
	w.finish()
	w.stays(dir, "")

	w = newWorld(t)
	dir = w.taskFolder("unfinished")
	w.stop()
	w.after += Grace + 1e9
	w.sweep()
	w.stays(dir, "")

	w = newWorld(t)
	dir = w.taskFolder("shared")
	w.sessions = append(w.sessions, wire.Session{SessionID: "22222222-2222-4222-8222-222222222222", Pid: 2, Cwd: dir})
	w.finish()
	w.stays(dir, wire.StaysShared)

	w = newWorld(t)
	dir = w.taskFolder("busy")
	w.workingIn = []string{dir}
	w.finish()
	w.stays(dir, wire.StaysInUse)

	w = newWorld(t)
	dir = w.taskFolder("replaced")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(w.root, "elsewhere"))
	if err := os.Symlink(filepath.Join(w.root, "elsewhere"), dir); err != nil {
		t.Fatal(err)
	}
	w.finish()
	w.stays(dir, wire.StaysOutside)
	w.stays(filepath.Join(w.root, "elsewhere"), "")
}
