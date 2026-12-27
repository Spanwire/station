// Package speed measures how fast a model writes, in tokens per second, from the answers of
// real turns: the time the model spent writing, against the tokens its answer said it wrote.
package speed

import "time"

const (
	// minWrite is how long a turn must have written for its speed to say anything.
	minWrite = 2 * time.Second
	// minTokens is how many tokens a turn must have written for its speed to say anything.
	minTokens = 50
	// keepTurns is how many of the newest turns a Meter keeps.
	keepTurns = 5
)

// Turn is the time the model spent writing in one turn. The zero value is ready to use.
// Not safe for use from several goroutines at once: the driver holds its lock.
type Turn struct {
	total   time.Duration   // writing time of the stretches that have ended
	start   time.Time       // when the open stretch began; zero when none is open
	last    time.Time       // the last piece of the open stretch
	open    bool            // a stretch is open
	writing map[string]bool // tool ids whose input is being written
}

// Wrote notes that the model wrote a piece of text at at. The first piece after a pause begins a
// stretch of writing; every further piece extends it.
func (t *Turn) Wrote(at time.Time) {
	if !t.open {
		t.start, t.last, t.open = at, at, true
		return
	}
	t.last = at
}

// ToolBegun notes that the model begins to write a tool's input at at. It counts as a piece
// like Wrote, and the id is remembered as being written.
func (t *Turn) ToolBegun(id string, at time.Time) {
	t.Wrote(at)
	if id != "" {
		if t.writing == nil {
			t.writing = map[string]bool{}
		}
		t.writing[id] = true
	}
}

// ToolCalled notes that the input of the tool id was written at at. Only when the id is being
// written: the stretch is extended to at and ends there, and the id is no longer being written.
// For any other id nothing happens, so progress of a running tool never counts.
func (t *Turn) ToolCalled(id string, at time.Time) {
	if !t.writing[id] {
		return
	}
	delete(t.writing, id)
	if t.open {
		if at.After(t.start) {
			t.total += at.Sub(t.start)
		}
		t.open = false
	}
}

// seconds is how long the model wrote in this turn: the ended stretches, plus the open one up
// to its last piece.
func (t Turn) seconds() time.Duration {
	if !t.open || !t.last.After(t.start) {
		return t.total
	}
	return t.total + t.last.Sub(t.start)
}

// entry is one finished turn a Meter keeps.
type entry struct {
	tokens  int64
	written time.Duration
	at      time.Time
}

// Meter is what one agent's last turns came to. The zero value is ready to use.
// Not safe for use from several goroutines at once: the driver holds its lock.
type Meter struct {
	turns []entry
}

// Add takes a finished turn and the tokens its answer said it wrote, finished at at. A turn that
// wrote for less than minWrite or with fewer than minTokens is left out, because it says too little.
func (m *Meter) Add(turn Turn, tokens int64, at time.Time) {
	written := turn.seconds()
	if written < minWrite || tokens < minTokens {
		return
	}
	m.turns = append(m.turns, entry{tokens: tokens, written: written, at: at})
	if len(m.turns) > keepTurns {
		m.turns = append([]entry(nil), m.turns[len(m.turns)-keepTurns:]...)
	}
}

// PerSecond is the tokens of the last turns it took, divided by the seconds those turns wrote,
// and the time of the newest of them; false when it took none.
func (m Meter) PerSecond() (float64, time.Time, bool) {
	if len(m.turns) == 0 {
		return 0, time.Time{}, false
	}
	var tokens int64
	var written time.Duration
	for _, e := range m.turns {
		tokens += e.tokens
		written += e.written
	}
	if written <= 0 {
		return 0, time.Time{}, false
	}
	return float64(tokens) / written.Seconds(), m.turns[len(m.turns)-1].at, true
}
