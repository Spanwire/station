package driver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
)

// openCodeImages adds an OpenCode that says in initialize whether it takes images, with a model set to text only or not.
func openCodeImages(says, textOnly bool) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		script, _ := json.Marshal(fakeagent.Script{Images: says})
		o.Agents[agent.OpenCode] = acprunner.New(acprunner.Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvScript + "=" + string(script)}, ModeOption: "mode", Modes: agent.OpenCodeModes, TextOnly: textOnly}, o.Spawner)
		o.Models = map[string]string{agent.OpenCode: OpenCodeModel("m")}
	}
}

// sendImage sends the session a prompt with an image and says what it was refused with.
func sendImage(d *Driver, id string) error {
	raw, _ := imagePrompt(id, "sw-1", "what is this?", 4).Marshal()
	return d.Send(context.Background(), id, raw)
}

// An OpenCode session takes images only when OpenCode says so and the station's setting is on (#155).
func TestOpenCodeTakesImages(t *testing.T) {
	for name, c := range map[string]struct{ says, setting, want bool }{
		"OpenCode says so, the setting is on":  {true, true, true},
		"OpenCode says so, the setting is off": {true, false, false},
		"only the setting is on":               {false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, fakeagent.Script{}, false, openCodeImages(c.says, !c.setting))
			r, err := f.d.Start(context.Background(), openCodeStart(""))
			if err != nil {
				t.Fatal(err)
			}
			if got := takesImages(f, t, r.SessionID); got != c.want {
				t.Errorf("the snapshot says images: %v", got)
			}
			err = sendImage(f.d, r.SessionID)
			if c.want && err != nil || !c.want && (err == nil || !strings.Contains(err.Error(), "takes no images")) {
				t.Errorf("an image: %v", err)
			}
		})
	}
}

// Sessions from before the model was set to text only, one running and one stopped, take no images once the station
// restarted.
func TestSessionsFromBeforeTextOnlyTakeNoImages(t *testing.T) {
	ctx := context.Background()
	station := stations(t, startSupervisor(t))
	d, restart := station(&poster{}, openCodeImages(true, false))
	var ids []string
	for range 2 {
		r, err := d.Start(ctx, openCodeStart(""))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.SessionID)
	}
	if f := (&fixture{d: d}); !takesImages(f, t, ids[0]) || !takesImages(f, t, ids[1]) {
		t.Fatal("the sessions take no images before the restart")
	}
	if err := d.Stop(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	restart()

	d, stop := station(&poster{}, openCodeImages(true, true))
	t.Cleanup(func() {
		for _, id := range ids {
			_ = d.Stop(ctx, id)
		}
		stop()
	})
	f := &fixture{d: d}
	waitFor(t, "the running session taken over", func() bool { return f.session(t, ids[0]).Status == "idle" })
	for i, id := range ids {
		waitFor(t, "no images", func() bool { return !takesImages(f, t, id) })
		if err := sendImage(d, id); err == nil || !strings.Contains(err.Error(), "takes no images") {
			t.Errorf("session %d: %v", i, err)
		}
	}
	if s := f.session(t, ids[1]); s.Status != "stopped" {
		t.Errorf("a refused image resumed the session: %s", s.Status)
	}
}
