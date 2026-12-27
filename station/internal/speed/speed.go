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
	// WaitsWindow is how long a wait stays in a Waits.
	WaitsWindow = 2 * time.Minute
)

// Turn is the time the model spent writing in one turn. The zero value is ready to use.
// Not safe for use from several goroutines at once: the driver holds its lock.
type Turn struct {
	total   time.Duration   // writing time of the stretches that have ended
	start   time.Time       // when the open stretch began; zero when none is open
	last    time.Time       // the last piece of the open stretch
	open    bool            // a stretch is open
	writing map[string]bool // tool ids whose input is being written
	asked   time.Time       // when the model was last asked, waiting for a piece; zero when it was not asked
	askedOn bool            // the model is asked and no piece has come since
	openIds map[string]bool // tool ids begun and not yet ended
}

// Asked notes that the model is asked from at on: the wait ends at the first piece after it.
// A later Asked before a piece came replaces the earlier one.
func (t *Turn) Asked(at time.Time) {
	t.asked, t.askedOn = at, true
}

// waitOf reports the wait a piece at at ends, clearing the ask, or false when the model was not asked.
func (t *Turn) waitOf(at time.Time) (time.Duration, bool) {
	if !t.askedOn {
		return 0, false
	}
	t.askedOn = false
	return at.Sub(t.asked), true
}

// Wrote notes that the model wrote a piece of text at at. The first piece after a pause begins a
// stretch of writing; every further piece extends it. It returns the wait this piece ended and true,
// or 0 and false when the model was not asked, or a piece had already ended the wait.
func (t *Turn) Wrote(at time.Time) (time.Duration, bool) {
	wait, ok := t.waitOf(at)
	if !t.open {
		t.start, t.last, t.open = at, at, true
		return wait, ok
	}
	t.last = at
	return wait, ok
}

// ToolBegun notes that the model begins to write a tool's input at at. It counts as a piece
// like Wrote, and the id is remembered as being written. It returns the wait this piece ended
// and true, or 0 and false when the model was not asked, or a piece had already ended the wait.
func (t *Turn) ToolBegun(id string, at time.Time) (time.Duration, bool) {
	wait, ok := t.Wrote(at)
	if id != "" {
		if t.writing == nil {
			t.writing = map[string]bool{}
		}
		t.writing[id] = true
		if t.openIds == nil {
			t.openIds = map[string]bool{}
		}
		t.openIds[id] = true
	}
	return wait, ok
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

// ToolEnded notes that the tool id completed or failed at at. An id that was never begun does
// nothing. Once no tool begun is still open, the model is asked from at on, as Asked; while
// another one is open, nothing: the model is only asked again once all have ended. An id begun
// and ended without ToolCalled between counts as ended too, and is no longer being written.
func (t *Turn) ToolEnded(id string, at time.Time) {
	if !t.openIds[id] {
		return
	}
	delete(t.openIds, id)
	delete(t.writing, id)
	if len(t.openIds) == 0 {
		t.Asked(at)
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

// waitEntry is one wait a Waits keeps: how long, and when it ended.
type waitEntry struct {
	wait time.Duration
	at   time.Time
}

// Waits is the newest waits of one agent, how long the model took until its first piece.
// The zero value is ready to use. Not safe for use from several goroutines at once: the driver
// holds its lock.
type Waits struct {
	waits []waitEntry
}

// Add takes a wait that ended at at, dropping what is older than WaitsWindow before at, so the
// list stays small.
func (w *Waits) Add(wait time.Duration, at time.Time) {
	w.waits = append(w.waits, waitEntry{wait: wait, at: at})
	cutoff := at.Add(-WaitsWindow)
	kept := w.waits[:0]
	for _, e := range w.waits {
		if !e.at.Before(cutoff) {
			kept = append(kept, e)
		}
	}
	w.waits = kept
}

// Quick is the newest wait that ended at or after since and was shorter than under, with the
// time it ended; false when there is none.
func (w Waits) Quick(since time.Time, under time.Duration) (time.Duration, time.Time, bool) {
	var best waitEntry
	found := false
	for _, e := range w.waits {
		if e.at.Before(since) || e.wait >= under {
			continue
		}
		if !found || !e.at.Before(best.at) {
			best, found = e, true
		}
	}
	if !found {
		return 0, time.Time{}, false
	}
	return best.wait, best.at, true
}
