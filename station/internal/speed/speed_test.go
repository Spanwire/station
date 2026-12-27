package speed

import (
	"math"
	"testing"
	"time"
)

var base = time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return base.Add(d) }

func textTurn() Turn {
	var t Turn
	t.Wrote(at(0))
	t.Wrote(at(3 * time.Second))
	return t
}

func TestTextOnly(t *testing.T) {
	var m Meter
	m.Add(textTurn(), 100, at(3*time.Second))
	per, when, ok := m.PerSecond()
	if !ok || math.Abs(per-100.0/3) > 1e-9 || !when.Equal(at(3*time.Second)) {
		t.Fatalf("got %v %v %v", per, when, ok)
	}
}

func TestToolInputCountsAndToolRunDoesNot(t *testing.T) {
	var turn Turn
	turn.Wrote(at(0))
	turn.ToolBegun("c1", at(time.Second))
	turn.ToolCalled("c1", at(3*time.Second))
	turn.Wrote(at(8 * time.Second)) // the tool ran for 5 seconds between the stretches
	turn.Wrote(at(9 * time.Second))
	var m Meter
	m.Add(turn, 200, at(9*time.Second))
	per, _, ok := m.PerSecond()
	if !ok || per != 50 { // 3 seconds, then 1 second: 200 tokens over 4 seconds
		t.Fatalf("got %v %v", per, ok)
	}
}

func TestProgressOfARunningToolDoesNotCount(t *testing.T) {
	var turn Turn
	turn.ToolBegun("c1", at(0))
	turn.ToolCalled("c1", at(2*time.Second))
	turn.ToolCalled("c1", at(5*time.Second))    // progress: the input was already written
	turn.ToolCalled("other", at(9*time.Second)) // never begun
	var m Meter
	m.Add(turn, 100, at(9*time.Second))
	per, _, ok := m.PerSecond()
	if !ok || per != 50 { // only the 2 seconds writing the input count
		t.Fatalf("got %v %v", per, ok)
	}
}

func TestATurnThatIsTooShortIsLeftOut(t *testing.T) {
	var turn Turn
	turn.Wrote(at(0))
	turn.Wrote(at(time.Second))
	var m Meter
	m.Add(turn, 100, at(time.Second))
	if _, _, ok := m.PerSecond(); ok {
		t.Fatal("a turn that wrote for less than 2 seconds was taken")
	}
}

func TestATurnWithTooFewTokensIsLeftOut(t *testing.T) {
	var m Meter
	m.Add(textTurn(), 49, at(3*time.Second))
	if _, _, ok := m.PerSecond(); ok {
		t.Fatal("a turn with fewer than 50 tokens was taken")
	}
}

func TestTheSixthTurnPushesTheFirstOut(t *testing.T) {
	var m Meter
	for i := 0; i < 6; i++ {
		var turn Turn
		start := at(time.Duration(i) * 10 * time.Second)
		turn.Wrote(start)
		turn.Wrote(start.Add(2 * time.Second))
		tokens := int64(200)
		if i == 0 {
			tokens = 100
		}
		m.Add(turn, tokens, start.Add(2*time.Second))
	}
	per, when, ok := m.PerSecond()
	if !ok || per != 100 || !when.Equal(at(52*time.Second)) { // the last five: 1000 tokens over 10 seconds
		t.Fatalf("got %v %v %v", per, when, ok)
	}
}

func TestAnEmptyMeterSaysFalse(t *testing.T) {
	var m Meter
	if per, when, ok := m.PerSecond(); ok || per != 0 || !when.IsZero() {
		t.Fatalf("got %v %v %v", per, when, ok)
	}
}
