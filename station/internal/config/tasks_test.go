package config

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTasksCheck(t *testing.T) {
	for _, ok := range []string{`{}`, `{"at_once":0}`, `{"at_once":3,"hours":"19:00-07:00"}`, `{"hours":"00:00-23:59"}`} {
		var tasks Tasks
		if err := json.Unmarshal([]byte(ok), &tasks); err != nil || tasks.Check() != nil {
			t.Errorf("%s: %v %v", ok, err, tasks.Check())
		}
	}
	for _, bad := range []string{`{"at_once":-1}`, `{"at_once":1.5}`, `{"atOnce":1}`, `{"hours":"19-07"}`, `{"hours":"24:00-07:00"}`, `{"hours":"07:00-07:00"}`, `{"hours":"7:00-19:00"}`} {
		var tasks Tasks
		if err := json.Unmarshal([]byte(bad), &tasks); err == nil && tasks.Check() == nil {
			t.Errorf("%s is taken", bad)
		}
	}
}

func TestTasksHours(t *testing.T) {
	at := func(clock string) time.Time {
		v, err := time.ParseInLocation("15:04", clock, time.FixedZone("here", 3600))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		hours, clock string
		open         bool
	}{
		{"", "03:00", true},
		{"09:00-17:00", "09:00", true}, {"09:00-17:00", "17:00", false}, {"09:00-17:00", "08:59", false},
		{"19:00-07:00", "23:00", true}, {"19:00-07:00", "06:59", true}, {"19:00-07:00", "07:00", false}, {"19:00-07:00", "12:00", false},
	} {
		if got := (Tasks{Hours: c.hours}).Open(at(c.clock)); got != c.open {
			t.Errorf("%q at %s: %v", c.hours, c.clock, got)
		}
	}
}

func TestManagedTasksReplaceTheConfigurations(t *testing.T) {
	two, zero := 2, 0
	a, err := ReadManaged(managedFixture(t, `{"tasks":{"at_once":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Tasks: &Tasks{AtOnce: &two, Hours: "19:00-07:00"}}.WithManaged(a)
	if c.Tasks == nil || *c.Tasks.AtOnce != zero || c.Tasks.Hours != "" {
		t.Fatalf("%+v", c.Tasks)
	}
	for _, bad := range []string{`{"tasks":null}`, `{"tasks":{"hours":"night"}}`, `{"tasks":{"atOnce":1}}`} {
		if _, err := ReadManaged(managedFixture(t, bad)); err == nil {
			t.Errorf("%s is taken", bad)
		}
	}
}
