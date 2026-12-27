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

func TestTheFirstPieceAfterAskedEndsTheWait(t *testing.T) {
	var turn Turn
	turn.Asked(at(0))
	wait, ok := turn.Wrote(at(1500 * time.Millisecond))
	if !ok || wait != 1500*time.Millisecond {
		t.Fatalf("got %v %v", wait, ok)
	}
	if wait, ok := turn.Wrote(at(3 * time.Second)); ok || wait != 0 {
		t.Fatalf("a further piece gave %v %v", wait, ok)
	}
}

func TestALaterAskedReplacesTheEarlierOne(t *testing.T) {
	var turn Turn
	turn.Asked(at(0))
	turn.Asked(at(2 * time.Second))
	wait, ok := turn.Wrote(at(2500 * time.Millisecond))
	if !ok || wait != 500*time.Millisecond {
		t.Fatalf("got %v %v", wait, ok)
	}
}

func TestAPieceWithoutAskedIsNoWait(t *testing.T) {
	var turn Turn
	if wait, ok := turn.Wrote(at(time.Second)); ok || wait != 0 {
		t.Fatalf("got %v %v", wait, ok)
	}
}

func TestToolBegunEndsTheWaitLikeWrote(t *testing.T) {
	var turn Turn
	turn.Asked(at(0))
	wait, ok := turn.ToolBegun("c1", at(time.Second))
	if !ok || wait != time.Second {
		t.Fatalf("got %v %v", wait, ok)
	}
	if wait, ok := turn.ToolBegun("c2", at(2*time.Second)); ok || wait != 0 {
		t.Fatalf("a further piece gave %v %v", wait, ok)
	}
}

func TestToolEndedAsksAgainWhenNoOtherToolIsOpen(t *testing.T) {
	var turn Turn
	turn.Asked(at(0))
	if _, ok := turn.ToolBegun("c1", at(time.Second)); !ok {
		t.Fatal("the first piece did not end the wait")
	}
	turn.ToolEnded("c1", at(3*time.Second))
	wait, ok := turn.Wrote(at(5 * time.Second))
	if !ok || wait != 2*time.Second {
		t.Fatalf("got %v %v", wait, ok)
	}
}

func TestToolEndedWhileAnotherToolIsOpenAsksNothing(t *testing.T) {
	var turn Turn
	turn.ToolBegun("c1", at(0))
	turn.ToolBegun("c2", at(time.Second))
	turn.ToolEnded("c1", at(2*time.Second))
	if wait, ok := turn.Wrote(at(3 * time.Second)); ok || wait != 0 {
		t.Fatalf("got %v %v while c2 was still open", wait, ok)
	}
	turn.ToolEnded("c2", at(4*time.Second))
	wait, ok := turn.Wrote(at(6 * time.Second))
	if !ok || wait != 2*time.Second {
		t.Fatalf("got %v %v", wait, ok)
	}
}

func TestToolEndedForAnIdNeverBegunDoesNothing(t *testing.T) {
	var turn Turn
	turn.ToolEnded("never", at(0))
	if wait, ok := turn.Wrote(at(time.Second)); ok || wait != 0 {
		t.Fatalf("got %v %v", wait, ok)
	}
	turn.Asked(at(2 * time.Second))
	turn.ToolEnded("never", at(3*time.Second))
	wait, ok := turn.Wrote(at(4 * time.Second))
	if !ok || wait != 2*time.Second {
		t.Fatalf("an unknown id moved the ask: got %v %v", wait, ok)
	}
}

func TestToolEndedWithoutToolCalledCountsAsEnded(t *testing.T) {
	var turn Turn
	turn.ToolBegun("c1", at(0))
	turn.ToolEnded("c1", at(2*time.Second))
	turn.ToolCalled("c1", at(5*time.Second)) // no longer being written: this ends nothing
	turn.Wrote(at(6 * time.Second))
	var m Meter
	m.Add(turn, 100, at(6*time.Second))
	per, _, ok := m.PerSecond()
	if !ok || math.Abs(per-100.0/6) > 1e-9 { // the stretch runs 0 to 6 seconds
		t.Fatalf("got %v %v", per, ok)
	}
}

func TestWaitsQuickIsTheNewestQuickNotTheShortest(t *testing.T) {
	var w Waits
	w.Add(time.Second, at(0))
	w.Add(2*time.Second, at(time.Second))
	wait, when, ok := w.Quick(at(0), 3*time.Second)
	if !ok || wait != 2*time.Second || !when.Equal(at(time.Second)) {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
	wait, when, ok = w.Quick(at(time.Second), 3*time.Second)
	if !ok || wait != 2*time.Second || !when.Equal(at(time.Second)) {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

func TestWaitsQuickNewerSlowDoesNotHideOlderQuick(t *testing.T) {
	var w Waits
	w.Add(time.Second, at(0))
	w.Add(5*time.Second, at(time.Second))
	wait, when, ok := w.Quick(at(0), 3*time.Second)
	if !ok || wait != time.Second || !when.Equal(at(0)) {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

func TestWaitsQuickExactlyUnderIsNotQuick(t *testing.T) {
	var w Waits
	w.Add(3*time.Second, at(0))
	if wait, when, ok := w.Quick(at(0), 3*time.Second); ok || wait != 0 || !when.IsZero() {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
	w.Add(2*time.Second, at(time.Second))
	wait, when, ok := w.Quick(at(0), 3*time.Second)
	if !ok || wait != 2*time.Second || !when.Equal(at(time.Second)) {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

func TestWaitsQuickSaysFalseWhenNoneAtOrAfterSince(t *testing.T) {
	var w Waits
	w.Add(time.Second, at(0))
	if wait, when, ok := w.Quick(at(time.Second), 3*time.Second); ok || wait != 0 || !when.IsZero() {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

func TestWaitsQuickEmptySaysFalse(t *testing.T) {
	var w Waits
	if wait, when, ok := w.Quick(at(0), 3*time.Second); ok || wait != 0 || !when.IsZero() {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}

func TestWaitsAddDropsWhatIsOlderThanTwoMinutes(t *testing.T) {
	var w Waits
	w.Add(time.Second, at(0))
	w.Add(2*time.Second, at(2*time.Minute+time.Second))
	wait, when, ok := w.Quick(at(0), 3*time.Second)
	if !ok || wait != 2*time.Second || !when.Equal(at(2*time.Minute+time.Second)) {
		t.Fatalf("got %v %v %v", wait, when, ok)
	}
}
