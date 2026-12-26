package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ContextShare is how many sessions share the context of a model server: a session gets this part of it, so a station
// takes no further task while that many run there (Spanwire #490).
const ContextShare = 3

// Tasks are the machine owner's limits on the tasks Spanwire hands this station (Spanwire #490, ADR 0039): they only
// narrow, and Spanwire's own setting can't widen them.
type Tasks struct {
	// AtOnce is how many sessions may run here for the station to take another task: 0 takes none; nil sets no limit.
	AtOnce *int `json:"at_once,omitempty"`
	// Hours is when the station takes tasks, "HH:MM-HH:MM" in the machine's local time, which may cross midnight;
	// "" is always.
	Hours string `json:"hours,omitempty"`
}

// UnmarshalJSON refuses a field it doesn't know: a misspelt limit must not pass as none.
func (t *Tasks) UnmarshalJSON(data []byte) error {
	type plain Tasks
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode((*plain)(t)); err != nil {
		return fmt.Errorf("tasks: %w", err)
	}
	return nil
}

var hoursPattern = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d-([01]\d|2[0-3]):[0-5]\d$`)

// Check refuses limits the station can't hold.
func (t Tasks) Check() error {
	if t.AtOnce != nil && *t.AtOnce < 0 {
		return errors.New("tasks.at_once: 0 (no tasks) or more")
	}
	if t.Hours == "" {
		return nil
	}
	from, to, _ := strings.Cut(t.Hours, "-")
	if !hoursPattern.MatchString(t.Hours) || from == to {
		return fmt.Errorf("tasks.hours %q: two different times of day, such as \"19:00-07:00\"", t.Hours)
	}
	return nil
}

// Open reports whether the station takes tasks at now, by the clock of now's zone: from the first time of Hours on,
// until the second.
func (t Tasks) Open(now time.Time) bool {
	from, to, ok := strings.Cut(t.Hours, "-")
	if !ok {
		return true
	}
	clock := now.Format("15:04")
	if from < to {
		return from <= clock && clock < to
	}
	return clock >= from || clock < to
}
