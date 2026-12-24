package driver

import (
	"context"
	"time"
)

// IdleCheckEvery is how often the station looks for driven sessions that stayed idle (ADR 0021).
var IdleCheckEvery = time.Minute

// IdleReason is the stoppedReason of a session the idle stop ended.
const IdleReason = "idle"

// watchIdle stops idle sessions every IdleCheckEvery until ctx ends.
func (d *Driver) watchIdle(ctx context.Context) {
	t := time.NewTicker(IdleCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.StopIdle(ctx)
		}
	}
}

// StopIdle stops, as Stop does, every driven session that stayed idle for the settings' StopIdleAfterMinutes: no
// turn running and no request waiting on a person, the station's or one from Remote Control or the terminal (the
// busy check of Reload), and no new message, relayed or in its transcript. Its conversation stays; the next prompt
// resumes it. 0 never stops one.
func (d *Driver) StopIdle(ctx context.Context) {
	limit := time.Duration(d.current().StopIdleAfterMinutes) * time.Minute
	if limit <= 0 {
		return
	}
	now := d.o.Now()
	for _, l := range d.idleFor(now, limit) {
		if d.o.RunningAs != nil && !l.other {
			r := d.runningAs(ctx, l, l.sess.ProcKey())
			if r.Busy || now.Sub(r.Wrote) < limit {
				continue
			}
		}
		d.mu.Lock()
		still := d.live[l.id] == l && idle(l, now, limit)
		if still {
			l.why = IdleReason
		}
		d.mu.Unlock()
		if still {
			if err := d.Stop(ctx, l.id); err != nil {
				d.o.Log.Error("driven session: stopping it after it stayed idle", "session", l.id, "error", err)
			}
		}
	}
}

// idleFor lists the running sessions that look idle for limit by what the station itself saw.
func (d *Driver) idleFor(now time.Time, limit time.Duration) []*live {
	d.mu.Lock()
	defer d.mu.Unlock()
	var due []*live
	for _, l := range d.live {
		if idle(l, now, limit) {
			due = append(due, l)
		}
	}
	return due
}

// idle says nothing went on in l for limit, and nothing is open. With d.mu held.
func idle(l *live, now time.Time, limit time.Duration) bool {
	return !l.closing && l.why == "" && len(l.prompts) == 0 && len(l.requests) == 0 && now.Sub(l.active) >= limit
}
