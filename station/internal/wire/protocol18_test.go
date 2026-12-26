package wire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Protocol 18: what finished sessions leave on the machine (Spanwire/spanwire#472, ADR 0048).
func TestProtocol18CleanUp(t *testing.T) {
	var s Snapshot
	roundTrip(t, "snapshot-driven.json", &s)
	if s.Station.WorkingCopies != CopiesKeep || s.Station.Limits.WorkingCopies != CopiesClean {
		t.Fatalf("setting %q, limit %q", s.Station.WorkingCopies, s.Station.Limits.WorkingCopies)
	}
	c := s.Station.CleanUp
	if c == nil || len(c.Waiting) != 1 || len(c.Kept) != 1 || c.Kept[0].Why != StaysUnpushed || c.Last == nil || len(c.Last.Removed) != 2 {
		t.Fatalf("clean up %+v", c)
	}
	if Protocol != 18 {
		t.Fatalf("protocol %d", Protocol)
	}
}

func TestProtocol18Finished(t *testing.T) {
	var c Command
	roundTrip(t, "command-finished.json", &c)
	var args FinishedArgs
	if err := json.Unmarshal(c.Args, &args); err != nil || c.Action != ActionFinished || len(args.Sessions) != 1 {
		t.Fatalf("%s %s %v", c.Action, c.Args, err)
	}
	sent, _ := json.Marshal(OkNull())
	if want := strings.Join(strings.Fields(string(fixture(t, "result-finished.json"))), ""); want != string(sent) {
		t.Fatalf("sessions noted as finished are answered with %s, want %s", sent, want)
	}
	var refused Result
	roundTrip(t, "result-finished-refused.json", &refused)
	if refused.OK || !strings.HasPrefix(refused.Error, "refused: ") {
		t.Fatalf("%+v", refused)
	}
}

// Nothing Spanwire sends with finished could say what to remove: it has the sessions and no other field.
func TestFinishedArgsHoldOnlySessions(t *testing.T) {
	a := reflect.TypeOf(FinishedArgs{})
	if a.NumField() != 1 || a.Field(0).Name != "Sessions" {
		t.Fatalf("FinishedArgs has %d fields; finished takes the sessions alone", a.NumField())
	}
}

// A station whose owner turned it off says only that; one before anything went says null.
func TestCleanUpAbsentAndEmpty(t *testing.T) {
	off := Station{DrivenStation: &DrivenStation{Limits: &StationLimits{WorkingCopies: CopiesOff}}}
	out, _ := json.Marshal(off)
	if strings.Contains(string(out), "cleanUp") || strings.Count(string(out), "workingCopies") != 1 {
		t.Fatalf("%s", out)
	}
	on := Station{DrivenStation: &DrivenStation{}}
	on.CleanUp = &CleanUp{Waiting: []string{}, Kept: []KeptCopy{}}
	out, _ = json.Marshal(on)
	if !strings.Contains(string(out), `"cleanUp":{"waiting":[],"kept":[],"last":null}`) {
		t.Fatalf("%s", out)
	}
}
