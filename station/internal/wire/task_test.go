package wire

import "testing"

// A session/new for a task names it in MetaTask (ADR 0063); one without it is no task's.
func TestSessionNewForATask(t *testing.T) {
	var m rpc
	strict(t, fixture(t, "acp-session-new-task.json"), &m)
	var p SessionNewParams
	strict(t, m.Params, &p)
	if p.Meta.Task != "5f0b9c2e-3a14-4d7b-8e61-2c9a7d4f0b13" || p.Meta.Agent != "opencode" || p.Meta.Mode != "work" {
		t.Fatalf("session/new %+v", p.Meta)
	}
	strict(t, fixture(t, "acp-session-new.json"), &m)
	p = SessionNewParams{}
	strict(t, m.Params, &p)
	if p.Meta.Task != "" {
		t.Fatalf("a start of no task names %q", p.Meta.Task)
	}
}
