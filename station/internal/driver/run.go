package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/cli/station/internal/acp"
	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/appstop"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/shell"
	"github.com/Spanwire/cli/station/internal/wire"
)

// Start starts a driven session and sends it its first prompt.
func (d *Driver) Start(ctx context.Context, a wire.StartArgs) (wire.StartResult, error) {
	registered := false
	folder, mode, err := d.checkStart(ctx, a)
	if err != nil {
		return wire.StartResult{}, err
	}
	if err := d.checkContained(ctx, a); err != nil {
		return wire.StartResult{}, err
	}
	if a.Task != "" && !d.o.Contain {
		if folder, err = d.taskFolder(folder); err != nil {
			return wire.StartResult{}, err
		}
		made := folder
		defer func() {
			if !registered {
				_ = os.Remove(made) // only while empty: a session that didn't start left nothing in it
			}
		}()
	}
	if err := d.checkRemoteControl(ctx, a.RemoteControl); err != nil {
		return wire.StartResult{}, err
	}
	var settings map[string]any
	if !d.o.Contain {
		if settings, err = d.toolSettings(a.Tool, folder, a.Selection, true); err != nil {
			return wire.StartResult{}, err
		}
	}
	tool := agent.ToolOf(a.Tool)
	runner, err := d.startRunner(tool)
	if err != nil {
		return wire.StartResult{}, err
	}
	named, release, err := d.startNamed(ctx, &a)
	if err != nil {
		return wire.StartResult{}, err
	}
	defer release()
	if d.o.Contain && a.Spanwire && container.CheckToken(a.ClaudeToken) != nil {
		return wire.StartResult{}, errNoStarterToken
	}
	box, err := d.contain(ctx, folder, a.Task != "")
	if err != nil {
		return wire.StartResult{}, err
	}
	if box != nil && a.Spanwire {
		box.UserToken = true
		d.o.Containers.Keep(box.Name, a.ClaudeToken)
	}
	defer func() {
		if !registered {
			d.uncontain(ctx, box)
		}
	}()
	sess, err := runner.Start(ctx, agent.StartSpec{Name: a.Name, Folder: folder, Mode: mode, Model: a.Model, Prompt: a.Prompt, MCP: a.MCP, RemoteControl: a.RemoteControl,
		AgentName: named.name, Settings: settings, Task: a.Task != "", Container: box})
	if err != nil {
		return wire.StartResult{}, err
	}
	dir, _ := agent.CheckFolder(folder, d.roots.Get())
	e := agent.Entry{SessionID: sess.ID(), AgentSessionID: agentSessionID(sess), Name: a.Name, Folder: dir, Agent: tool, Runner: runner.Name(), Mode: mode, Model: a.Model,
		Created: d.o.Now().UTC(), RemoteControl: a.RemoteControl, Modes: sess.Modes(), Images: agent.TakesImages(sess), ProcKey: sess.ProcKey(), Gen: 1,
		AgentName: named.name, Key: named.key, AgentReason: named.reason, Selection: kept(a.Selection), Task: a.Task != "", Container: box}
	e.FirstRequest = firstRequest(tool, agent.TextPrompt(e.SessionID, a.Prompt))
	if err := d.o.Registry.Put(e); err != nil {
		_ = sess.Close(ctx)
		return wire.StartResult{}, err
	}
	registered = true
	if a.Task != "" && box == nil && d.o.TaskFolder != nil {
		d.o.TaskFolder(e.SessionID, dir)
	}
	l := d.adopt(e, runner, sess)
	if a.Prompt != "" {
		if err := d.prompt(ctx, l, agent.TextPrompt(e.SessionID, a.Prompt)); err != nil {
			return wire.StartResult{}, err
		}
	}
	d.o.Changed()
	return wire.StartResult{ShortID: e.SessionID[:8], Name: a.Name, SessionID: e.SessionID, ReachableAs: reachableAs(e)}, nil
}

// namedStart is what a start of a presence station's named session gets: its agent's name, the key it keeps, and why
// it has no agent of its own when it hasn't.
type namedStart struct{ name, key, reason string }

// startNamed claims the agent a start names on a presence station and fills a's Spanwire MCP server with it; release
// gives the claim back once the session is in the registry. A start that names none, or brings its own MCP server,
// gets nothing.
func (d *Driver) startNamed(ctx context.Context, a *wire.StartArgs) (namedStart, func(), error) {
	if d.o.Named == nil || a.Agent == "" || a.MCP != nil {
		return namedStart{}, func() {}, nil
	}
	release, err := d.claimAgent(a.Agent)
	if err != nil {
		return namedStart{}, nil, err
	}
	n := namedStart{name: a.Agent, key: newKey()}
	var keep bool
	a.MCP, n.reason, keep = d.namedAgent(ctx, n.name, n.key)
	if !keep {
		n.key = ""
	}
	return n, release, nil
}

// checkStart holds a start to the settings: its first prompt, its mode (the default mode when it names none) and
// its folder (the first root when it names none). A folder outside the roots is refused, unless the person on the
// machine lets it in (outside). It returns the folder and the mode.
func (d *Driver) checkStart(ctx context.Context, a wire.StartArgs) (folder, mode string, err error) {
	if a.DrivenStart == nil || !a.Driven {
		return "", "", errors.New("not a driven start")
	}
	if n := len([]rune(a.Prompt)); n > run.MaxText {
		return "", "", fmt.Errorf("%w: the prompt has %d characters; the most a station passes on is %d", agent.ErrRefused, n, run.MaxText)
	}
	set, filter := d.current(), d.filterNow()
	if err := filter.CheckPromptText(a.Prompt); err != nil {
		return "", "", err
	}
	if err := d.checkTool(a); err != nil {
		return "", "", err
	}
	filter.Known = agent.ModesOf(a.Tool)
	mode = a.Mode
	if mode == "" {
		mode = defaultModeOf(a.Tool, set.DefaultMode)
	}
	if err := filter.CheckMode(mode); err != nil {
		return "", "", err
	}
	if len(set.Roots) == 0 && d.o.ManagedFolders {
		return "", "", fmt.Errorf("%w: the machine's administrator allows this station no folder, or their file can't be used (the station's log says why), so no session can start", agent.ErrRefused)
	}
	if len(set.Roots) == 0 {
		return "", "", fmt.Errorf("%w: this station has no approved folders, so no session can start; only the person at this machine can add one, there, with `%s <folder>`, or install the station again", agent.ErrRefused, d.o.AddFolder)
	}
	if a.Folder != nil {
		folder = *a.Folder
	}
	if folder == "" {
		folder = set.Roots[0]
	}
	if _, err := agent.CheckFolder(folder, set.Roots); err != nil {
		if folder, err = d.outside(ctx, folder, err); err != nil {
			return "", "", err
		}
	}
	return folder, mode, nil
}

// outside answers a start whose folder CheckFolder refused with err: a folder outside the roots is let in when the
// person on the machine approves it and it was added to the roots (Options.OutsideFolder, ADR 0025); otherwise the
// refusal says that the person can add it on the machine. Every other refusal stays as it is. The start goes on in
// the folder as it was approved, resolved, and only while it still resolves to itself: a link swapped in after the
// dialog can't move it elsewhere.
func (d *Driver) outside(ctx context.Context, folder string, err error) (string, error) {
	if !errors.Is(err, agent.ErrOutside) {
		return "", err
	}
	if d.o.OutsideFolder == nil {
		return "", d.addHint(err, folder)
	}
	dir, rerr := filepath.EvalSymlinks(filepath.Clean(folder))
	if rerr != nil {
		return "", err
	}
	ok, aerr := d.o.OutsideFolder(ctx, dir)
	switch {
	case aerr != nil:
		d.o.Log.Info("driven sessions: a start outside the station's folders was not approved", "folder", dir, "error", aerr)
		return "", d.addHint(err, folder)
	case !ok:
		return "", fmt.Errorf("%w: the person on this machine refused a session in %s", agent.ErrRefused, dir)
	}
	if now, cerr := agent.CheckFolder(dir, d.current().Roots); cerr != nil || now != dir {
		return "", fmt.Errorf("%w: %s changed while it was being approved", agent.ErrRefused, dir)
	}
	return dir, nil
}

// addHint is a refusal of folder for lying outside the roots, with the command that adds it on the machine.
func (d *Driver) addHint(err error, folder string) error {
	if !errors.Is(err, agent.ErrOutside) {
		return err
	}
	if d.o.ManagedFolders {
		return fmt.Errorf("%w. The machine's administrator sets them, in a file only root can write", err)
	}
	return fmt.Errorf("%w. Only the person at this machine can allow it, there, with `%s %s`, which asks them to confirm", err, d.o.AddFolder, shellWord(folder))
}

// shellWord is s as one word for a shell: as it is when it holds only safe characters, else in single quotes.
func shellWord(s string) string {
	safe := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%~,=", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return shell.Quote(s)
}

// checkTool refuses a start for an agent the station doesn't offer, and what only Claude Code has for another: Remote
// Control, and connectors and plugins (a selection other than "all"), ADR 0035.
func (d *Driver) checkTool(a wire.StartArgs) error {
	tool := agent.ToolOf(a.Tool)
	if !d.offered(tool) {
		return fmt.Errorf("%w: this station runs no agent %q (it offers %s)", agent.ErrRefused, a.Tool, strings.Join(d.offeredIDs(), ", "))
	}
	k := agent.KindOf(tool)
	if a.RemoteControl && !k.RemoteControl {
		return fmt.Errorf("%w: Remote Control is Claude Code's; a %s session has none", agent.ErrRefused, tool)
	}
	if !a.Selection.IsAll() && !k.Connectors {
		return fmt.Errorf("%w: connectors and plugins are Claude Code's; a %s session runs with only Spanwire's MCP server", agent.ErrRefused, tool)
	}
	if model := d.o.Models[tool]; k.StationModel && a.Model != nil && *a.Model != model {
		return fmt.Errorf("%w: a %s session runs the model its station sets (%s); only the station's owner can change it, on its machine", agent.ErrRefused, tool, model)
	}
	return nil
}

// offeredIDs are the ids of the agents the station offers.
func (d *Driver) offeredIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for _, o := range d.offers(true, "") {
		ids = append(ids, o.ID)
	}
	return ids
}

// toolSettings are a session's own flag settings: its selection's for Claude Code; another agent has no connectors
// to turn off, so none (checkTool refused a selection other than "all" for it).
func (d *Driver) toolSettings(tool, folder string, s *wire.Selection, check bool) (map[string]any, error) {
	if agent.ToolOf(tool) != agent.ClaudeCode {
		if check && !s.IsAll() {
			return nil, fmt.Errorf("%w: connectors and plugins are Claude Code's", agent.ErrRefused)
		}
		return nil, nil
	}
	return d.selectionSettings(folder, s, check)
}

// startRunner is the runner new sessions of tool start with: another agent's own, or for Claude Code stream-json
// while the ACP adapter installs.
func (d *Driver) startRunner(tool string) (agent.Agent, error) {
	if tool != agent.ClaudeCode {
		return d.runnerOf(agent.Entry{Agent: tool})
	}
	if d.o.Contain {
		return d.runnerFor(RunnerContainer)
	}
	d.mu.Lock()
	name := d.o.Runner
	d.mu.Unlock()
	if name == RunnerInstalling {
		name = RunnerStreamJSON // until the ACP adapter is ready
	}
	return d.runnerFor(name)
}

// prompt sends the station's own prompt (the first, or one sent again after a resume).
func (d *Driver) prompt(ctx context.Context, l *live, p agent.PromptParams) error {
	d.mu.Lock()
	d.next++
	pid := json.RawMessage(strconv.Quote(acp.StationPrefix + "p" + strconv.FormatInt(d.next, 10)))
	d.mu.Unlock()
	m, err := acp.NewRequest(pid, agent.MethodPrompt, p)
	if err != nil {
		return err
	}
	if l.oneAtATime() {
		return d.submit(p.SessionID, l, m, p)
	}
	d.sent(p.SessionID, l, m, p)
	return l.sess.Send(ctx, m)
}

// adopt follows a session with a process.
func (d *Driver) adopt(e agent.Entry, a agent.Agent, sess agent.Session) *live {
	l := d.newLive(e, a, sess)
	d.follow(l)
	return l
}

// newLive is a session with a process, not followed yet.
func (d *Driver) newLive(e agent.Entry, a agent.Agent, sess agent.Session) *live {
	l := &live{id: e.SessionID, other: agent.ToolOf(e.Agent) != agent.ClaudeCode, kind: agent.ToolOf(e.Agent), container: e.Container, sess: sess, agent: a, seq: e.Seq, posted: e.Seq, lineSeq: e.LineSeq, replayTo: e.LineSeq, gen: max(e.Gen, 1), images: e.Images, prompts: map[string]agent.PromptParams{}, requests: map[string]*openRequest{}, setModes: map[string]string{}, retried: map[string]bool{},
		subs: map[string]wire.Subagent{}, gone: make(chan struct{}), mode: e.Mode, model: e.Model, status: "idle", since: d.o.Now(), active: d.o.Now()}
	for _, id := range e.Prompts { // open when the station stopped; what the agent answered meanwhile comes with its lines
		l.prompts[id], l.status = agent.PromptParams{}, "working"
	}
	if d.recorded(e.Agent) {
		l.rec = d.o.Records.Open(e.SessionID, l.gen)
	}
	return l
}

// follow makes l the session's live one and relays what its agent says.
func (d *Driver) follow(l *live) {
	d.mu.Lock()
	if old := d.live[l.id]; old != nil {
		old.closing = true
	}
	d.live[l.id] = l
	d.mu.Unlock()
	if l.container != nil && d.o.RunningAs != nil {
		go d.watchContained(l)
	}
	go d.pump(l.id, l)
}

// Run takes over the sessions that were running when the station stopped, then posts batches and stops idle
// sessions (ADR 0021) until ctx ends.
func (d *Driver) Run(ctx context.Context) error {
	d.keepGitIncludes()
	d.recover(ctx)
	go d.watchIdle(ctx)
	if d.o.AppStopDir != "" {
		go func() {
			stop := func(id string) { go d.stopFromApp(ctx, id) }
			if err := appstop.Watch(ctx, d.o.AppStopDir, stop, d.o.Log); err != nil {
				d.o.Log.Error("driven sessions: /stop from the Claude app won't work", "error", err)
			}
		}()
	}
	t := time.NewTicker(FlushEvery)
	defer t.Stop()
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			d.detach()
			return ctx.Err()
		case <-t.C:
		case <-d.kick:
		case <-d.ready:
			d.recover(ctx)
		}
		if !sleep(ctx, wait) {
			d.detach()
			return ctx.Err()
		}
		wait = d.flushOrBackOff(ctx, wait)
	}
}

// sleep waits d, false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// flushOrBackOff posts what is queued; it returns how long to wait before the next try: nothing after a success,
// twice the last wait after a failure (1 s to 30 s).
func (d *Driver) flushOrBackOff(ctx context.Context, wait time.Duration) time.Duration {
	if err := d.flush(ctx); err != nil {
		wait = min(max(2*wait, time.Second), 30*time.Second)
		d.o.Log.Warn("posting driven sessions' messages", "error", err, "retry", wait)
		return wait
	}
	return 0
}

// recover attaches to the processes a supervisor kept for sessions that were running, and resumes the rest.
func (d *Driver) recover(ctx context.Context) {
	entries, err := d.o.Registry.Load()
	if err != nil {
		d.o.Log.Error("driven sessions: reading the registry", "error", err)
		return
	}
	for _, e := range entries {
		e = d.withoutImages(e)
		if d.recoverable(e) {
			d.reattach(ctx, e)
		} else if d.leftBehind(e) {
			go d.resumeLeft(e.SessionID)
		}
	}
	d.o.Changed()
}

// withoutImages is e, and the registry's entry with it, without "takes images" where its agent is set to text only now:
// the session may have started before that (#155).
func (d *Driver) withoutImages(e agent.Entry) agent.Entry {
	if !e.Images {
		return e
	}
	if runner, err := d.runnerOf(e); err != nil || !agent.IsTextOnly(runner) {
		return e
	}
	e.Images = false
	if _, err := d.o.Registry.Update(e.SessionID, func(e *agent.Entry) { e.Images = false }); err != nil {
		d.o.Log.Warn("driven session: noting that it takes no images", "session", e.SessionID, "error", err)
	}
	return e
}

// leftBehind is a session whose process ended by itself while prompts waited, and that the station didn't resume before
// it stopped.
func (d *Driver) leftBehind(e agent.Entry) bool {
	if !e.Stopped {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.live[e.SessionID] == nil && len(d.leftOf(e.SessionID)) > 0
}

// recoverable is a session that ran when the station stopped and runs no more, whose runner is there.
func (d *Driver) recoverable(e agent.Entry) bool {
	if e.Stopped {
		return false
	}
	d.mu.Lock()
	_, running := d.live[e.SessionID]
	d.mu.Unlock()
	// Claude Code's ACP ones are taken over once the adapter is ready
	return !running && (!onMachineACP(e) || !d.installing())
}

// reattach attaches to the session's process if the supervisor still holds it, or else resumes the session; a
// session that can't be either is stopped, with the reason.
func (d *Driver) reattach(ctx context.Context, e agent.Entry) {
	runner, err := d.runnerOf(e)
	if err == nil && e.ProcKey != "" {
		var sess agent.Session
		if sess, err = runner.Attach(ctx, e.ProcKey, e.SessionID, e.LineSeq); err == nil {
			if m, ok := sess.(agent.Mapped); ok && e.AgentSessionID != "" {
				m.MapAgentSessionID(e.AgentSessionID)
			}
			l := d.newLive(e, runner, sess)
			d.takeLeft(l, true, e.Seq)
			d.follow(l)
			d.giveNext(l)
			if d.o.RelayedAgents && e.Key != "" {
				d.mu.Lock()
				l.lostAgent = true
				d.mu.Unlock()
			}
			d.o.Log.Info("driven session taken over", "session", e.SessionID)
			return
		}
	}
	if err == nil {
		_, err = d.resumeOnce(ctx, e)
	}
	if err == nil {
		return
	}
	reason := "not resumed after the station restarted: " + agent.Redact(err.Error())
	at := d.o.Now().UTC()
	_, _ = d.o.Registry.Update(e.SessionID, func(e *agent.Entry) {
		e.Stopped, e.StoppedReason, e.StoppedAt, e.ProcKey = true, reason, &at, ""
	})
	d.o.Log.Warn("driven session not resumed", "session", e.SessionID, "error", agent.Redact(err.Error()))
	d.dropLeft(e.SessionID, stoppedFor(reason))
}

// detach lets the processes run on (a supervisor holds them) while the station stops.
func (d *Driver) detach() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, l := range d.live {
		l.closing = true
		l.rec.Close(true)
		l.sess.Detach()
		delete(d.live, id)
	}
}

// agentSessionID is the agent's own id of a session, where it has one besides the station's (agent.Mapped).
func agentSessionID(sess agent.Session) string {
	if m, ok := sess.(agent.Mapped); ok {
		return m.AgentSessionID()
	}
	return ""
}
