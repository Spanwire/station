package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run/runtest"
)

// rmOutput is what Claude Code 2.1.337's `claude rm` printed when it kept a session (testdata/rm-*.txt).
func rmOutput(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestParseRefusal_UnpushedCommits(t *testing.T) {
	r, ok := ParseRefusal(rmOutput(t, "rm-unpushed.txt"))
	if !ok {
		t.Fatal("not a refusal")
	}
	want := Refusal{
		Text:            strings.TrimSpace(rmOutput(t, "rm-unpushed.txt")),
		Reason:          "2 unpushed commits on “worktree-rmprobe”: c367fc2 “probe 2” and 1 more. They exist on no remote, so deleting the worktree would lose them.",
		DiscardUnpushed: "c367fc25d61d81abacf10dc30a18052ac3f18083@de9e5f19876895fca9ba02ecd2f8fbed",
		Worktree:        "/home/you/projects/.claude/worktrees/rmprobe",
		Unpushed:        2,
	}
	if !reflect.DeepEqual(*r, want) {
		t.Fatalf("got  %+v\nwant %+v", *r, want)
	}
}

func TestParseRefusal_UncommittedChangesOfferNoValue(t *testing.T) {
	r, ok := ParseRefusal(rmOutput(t, "rm-uncommitted.txt"))
	if !ok || r.DiscardUnpushed != "" || r.Worktree != "/home/you/projects/.claude/worktrees/rmprobe" || r.Reason != "The worktree has uncommitted changes. Deleting it would lose them." {
		t.Fatalf("%+v", r)
	}
}

func TestParseRefusal_OtherWords(t *testing.T) {
	for _, out := range []string{"", "removed f6d8bfc1\n  worktree: “/x”", "no background session f6d8bfc1", "error: kept nothing"} {
		if _, ok := ParseRefusal(out); ok {
			t.Errorf("%q read as a refusal", out)
		}
	}
	// A value that could be read as a flag, or isn't <commit>@<worktree-id>, is not taken.
	r, ok := ParseRefusal("kept f6d8bfc1 — its worktree is still at \"/w\"\n  1 unpushed commit; claude rm f6d8bfc1 --discard-unpushed --force-remove-worktree")
	if !ok || r.DiscardUnpushed != "" || r.Worktree != "/w" || r.Unpushed != 1 {
		t.Fatalf("%+v", r)
	}
	// Only --force-remove-worktree offered: a refusal without a discard value.
	r, ok = ParseRefusal("kept f6d8bfc1 — the WorktreeRemove hook could not remove it\n  claude rm f6d8bfc1 --force-remove-worktree de9e5f19")
	if !ok || r.DiscardUnpushed != "" || r.Reason != "kept f6d8bfc1 — the WorktreeRemove hook could not remove it\n  claude rm f6d8bfc1 --force-remove-worktree de9e5f19" {
		t.Fatalf("%+v", r)
	}
}

func TestRemove_PassesTheDiscardValueOnlyWhenGiven(t *testing.T) {
	const value = "c367fc25d61d81abacf10dc30a18052ac3f18083@de9e5f19876895fca9ba02ecd2f8fbed"
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{
		"claude rm f6d8bfc1":                             {Out: rmOutput(t, "rm-unpushed.txt"), Fail: true},
		"claude rm f6d8bfc1 --discard-unpushed " + value: {Out: "removed f6d8bfc1\n  worktree: “/home/you/projects/.claude/worktrees/rmprobe”\n"},
	}}
	c := CLI{Runner: fake}
	err := c.Remove(context.Background(), "f6d8bfc1", "")
	var r *Refusal
	if !errors.As(err, &r) || r.DiscardUnpushed != value || err.Error() != strings.TrimSpace(rmOutput(t, "rm-unpushed.txt")) {
		t.Fatalf("%v", err)
	}
	if err := c.Remove(context.Background(), "f6d8bfc1", value); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls[1].Args; !reflect.DeepEqual(got, []string{"rm", "f6d8bfc1", "--discard-unpushed", value}) || !fake.Calls[1].Combined {
		t.Fatalf("ran %q", got)
	}
}

func TestRemove_OtherFailuresAreTheirWords(t *testing.T) {
	fake := &runtest.Fake{Replies: map[string]runtest.Reply{"claude rm f6d8bfc1": {Out: "no background session f6d8bfc1\n", Fail: true}}}
	err := CLI{Runner: fake}.Remove(context.Background(), "f6d8bfc1", "")
	var r *Refusal
	if err == nil || errors.As(err, &r) || err.Error() != "no background session f6d8bfc1" {
		t.Fatalf("%v", err)
	}
}

func TestRemove_RefusesBadInput(t *testing.T) {
	fake := &runtest.Fake{}
	c := CLI{Runner: fake}
	for _, tc := range [][2]string{{"--all", ""}, {"f6d8bfc1", "--force-remove-worktree"}, {"f6d8bfc1", "abc"}, {"f6d8bfc1", "c367fc2@-x"}, {"f6d8bfc1", "c367fc2@a b"}} {
		if err := c.Remove(context.Background(), tc[0], tc[1]); err == nil {
			t.Errorf("%q accepted", tc)
		}
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Calls)
	}
	for _, v := range []string{"c367fc25d61d81abacf10dc30a18052ac3f18083@de9e5f19876895fca9ba02ecd2f8fbed", "9f3c2e1a7b4d@wt-5c0e9a2d"} {
		if !ValidDiscardUnpushed(v) {
			t.Errorf("%q refused", v)
		}
	}
}
