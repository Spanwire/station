package claude

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

// JobKind is what kind of background work a session waits on (#29).
type JobKind string

const (
	JobCommand JobKind = "command" // a Bash command run with run_in_background
	JobAgent   JobKind = "agent"   // a subagent launched in the background
	JobMonitor JobKind = "monitor" // a Monitor watching a command's output
	JobWakeup  JobKind = "wakeup"  // a ScheduleWakeup: Claude prompts itself again later
)

// Job is background work the session started whose end the transcript doesn't tell yet: Claude Code notifies the
// session when it ends, so an idle session with a job waits on it, not on its person.
type Job struct {
	ID          string
	Kind        JobKind
	Description string
	StartedAt   time.Time // when the transcript says it started
	Until       time.Time // when it ends without a notification (a monitor's expiry, a wake-up's time); zero: only by one
}

// descriptionMax is the most runes of a job's description kept for the state's reason.
const descriptionMax = 80

var (
	toolUseMarker      = []byte(`"tool_use"`)
	notificationMarker = []byte(notificationMarkerText)

	notificationRe = regexp.MustCompile(`(?s)<task-notification>(.*?)</task-notification>`)
	taskIDRe       = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
	statusRe       = regexp.MustCompile(`<status>[a-z_]+</status>`)
)

// jobLine is a transcript line with the fields background jobs are read from.
type jobLine struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	Timestamp   string `json:"timestamp"`
	Origin      origin `json:"origin"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Attachment    *struct {
		Type        string          `json:"type"`
		Prompt      json.RawMessage `json:"prompt"`
		Origin      origin          `json:"origin"`
		CommandMode string          `json:"commandMode"` // "task-notification"; Claude Code before 2.1.350 writes no origin
	} `json:"attachment"`
	Operation string `json:"operation"` // queue-operation: "enqueue", "dequeue", "remove"
	Content   string `json:"content"`   // queue-operation: the queued prompt
}

// origin says who wrote a line; only Claude Code's own task notifications end a job, not a person quoting one.
type origin struct {
	Kind string `json:"kind"`
}

const (
	notificationOrigin     = "task-notification"
	notificationMarkerText = "<task-notification>"
)

// toolUseResult holds the fields of Claude Code's toolUseResult that say a call started background work, or stopped it.
type toolUseResult struct {
	BackgroundTaskID string `json:"backgroundTaskId"` // Bash with run_in_background
	Status           string `json:"status"`           // Agent: "async_launched" when it runs in the background
	AgentID          string `json:"agentId"`
	Description      string `json:"description"`
	TaskID           string `json:"taskId"`    // Monitor
	TimeoutMs        int64  `json:"timeoutMs"` // Monitor: it expires after this unless persistent
	Persistent       bool   `json:"persistent"`
	ScheduledForMs   int64  `json:"scheduledFor"` // ScheduleWakeup
	StoppedTaskID    string `json:"task_id"`      // TaskStop
}

// call is a tool call whose result the scan has not seen yet.
type call struct {
	name, description string
}

// jobs reads the background work a line starts or ends. Only the main conversation counts: a subagent's own jobs
// keep the subagent running, and the session waits on that as its job.
func (st *scanned) jobs(line []byte) {
	if !bytes.Contains(line, toolUseMarker) && !bytes.Contains(line, userMarker) && !bytes.Contains(line, notificationMarker) {
		return
	}
	var e jobLine
	if json.Unmarshal(line, &e) != nil || e.IsSidechain {
		return
	}
	switch e.Type {
	case "assistant":
		st.calledIn(e.Message.Content)
	case "user":
		at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
		st.answeredIn(e.Message.Content, e.ToolUseResult, at, e.Origin.Kind == notificationOrigin)
	case "attachment": // a notification queued while Claude was busy reaches the conversation as an attachment
		st.queuedIn(e)
	case "queue-operation": // and is queued first, sometimes the only line that tells a job's end
		if e.Operation == "enqueue" && strings.HasPrefix(strings.TrimSpace(e.Content), notificationMarkerText) {
			st.notified(e.Content)
		}
	}
}

// queuedIn reads a queued command's attachment: a task notification, with an origin or (before 2.1.350) only its
// command mode.
func (st *scanned) queuedIn(e jobLine) {
	a := e.Attachment
	if a == nil || a.Type != "queued_command" || (a.Origin.Kind != notificationOrigin && a.CommandMode != notificationOrigin) {
		return
	}
	var text string
	if json.Unmarshal(a.Prompt, &text) == nil {
		st.notified(text)
	}
}

// calledIn notes an assistant line's tool calls, for their results to say what they started.
func (st *scanned) calledIn(content json.RawMessage) {
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type == "tool_use" {
			if st.calls == nil {
				st.calls = map[string]call{}
			}
			st.calls[b.ID] = call{name: b.Name, description: inputDescription(b.Input)}
		}
	}
}

// answeredIn reads a user line: a task notification (notification), or a tool call's result.
func (st *scanned) answeredIn(content, result json.RawMessage, at time.Time, notification bool) {
	var text string
	if json.Unmarshal(content, &text) == nil {
		if notification {
			st.notified(text)
		} else {
			st.calls = nil // a person's prompt: a call still without a result was interrupted and never gets one
		}
		return
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if notification {
				st.notified(b.Text)
			}
		case "tool_result":
			c := st.calls[b.ToolUseID]
			delete(st.calls, b.ToolUseID)
			st.started(c, result, at)
		}
	}
}

// started notes the job a tool call's result says it started, or forgets the one a TaskStop stopped.
func (st *scanned) started(c call, raw json.RawMessage, at time.Time) {
	var r toolUseResult
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
		return
	}
	job := Job{StartedAt: at, Description: c.description}
	switch {
	case r.BackgroundTaskID != "":
		job.ID, job.Kind = r.BackgroundTaskID, JobCommand
	case r.Status == "async_launched" && r.AgentID != "":
		job.ID, job.Kind = r.AgentID, JobAgent
		if r.Description != "" {
			job.Description = r.Description
		}
	case c.name == "Monitor" && r.TaskID != "":
		job.ID, job.Kind = r.TaskID, JobMonitor
		if !r.Persistent && r.TimeoutMs > 0 {
			job.Until = at.Add(time.Duration(r.TimeoutMs) * time.Millisecond)
		}
	case c.name == "ScheduleWakeup" && r.ScheduledForMs > 0:
		job.ID, job.Kind, job.Until = "wakeup "+at.Format(time.RFC3339Nano), JobWakeup, time.UnixMilli(r.ScheduledForMs).UTC()
	case c.name == "TaskStop" && r.StoppedTaskID != "":
		delete(st.running, r.StoppedTaskID)
		return
	default:
		return
	}
	job.Description = truncate(strings.Join(strings.Fields(job.Description), " "), descriptionMax)
	if st.running == nil {
		st.running = map[string]Job{}
	}
	st.running[job.ID] = job
}

// notified forgets the jobs a text's task notifications say ended. A notification without a status is an event
// of a monitor that goes on, not its end.
func (st *scanned) notified(text string) {
	for _, m := range notificationRe.FindAllStringSubmatch(text, -1) {
		if id := taskIDRe.FindStringSubmatch(m[1]); id != nil && statusRe.MatchString(m[1]) {
			delete(st.running, strings.TrimSpace(id[1]))
		}
	}
}

// inputDescription is the description a tool call gives itself, "" when it has none.
func inputDescription(input json.RawMessage) string {
	var in struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(input, &in)
	return in.Description
}

// Jobs lists the background work the session of the transcript at path waits on, as Starts read it last: the jobs
// started since its process started (since) that have not ended and are not past their own end at now. A job from
// before since died with the process that ran it. Oldest first.
func (s *TaskScanner) Jobs(path string, since, now time.Time) []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.files[path]
	if st == nil {
		return nil
	}
	var jobs []Job
	for _, j := range st.running {
		if j.StartedAt.Before(since) || (!j.Until.IsZero() && !now.Before(j.Until)) {
			continue
		}
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool {
		if !jobs[a].StartedAt.Equal(jobs[b].StartedAt) {
			return jobs[a].StartedAt.Before(jobs[b].StartedAt)
		}
		return jobs[a].ID < jobs[b].ID
	})
	return jobs
}
