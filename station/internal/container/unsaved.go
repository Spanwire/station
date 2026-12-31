package container

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/wire"
)

// unsaved is what image/unsaved.js answers.
type unsaved struct {
	Dirty        int      `json:"dirty"`
	Unpushed     int      `json:"unpushed"`
	Stashes      int      `json:"stashes"`
	Repositories []string `json:"repositories"`
	Digest       string   `json:"digest"`
}

var digestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Unsaved says what would be lost with c's volume, nil for nothing. The check runs in a container over the volume, with
// no network and no login, since Git runs what a repository's configuration names. A check that fails says so in place
// of what would be lost: the person decides either way. The value to confirm with changes with the work.
func (p *Podman) Unsaved(ctx context.Context, c agent.Container) *wire.RemoveRefused {
	volumes, err := p.Volumes(ctx)
	if err != nil {
		return unchecked(c, err)
	}
	if !slices.Contains(volumes, c.Name) { // gone already
		return nil
	}
	out, err := p.podman(ctx, PrepareTimeout, nil, p.args(c.Name, "--network=none", nil, "/opt/spanwire/unsaved.js")...)
	if err != nil {
		if end := p.End(context.WithoutCancel(ctx), c); end != nil { // a check that hangs outlives its podman
			p.Log.Error("driven session: removing the container that checked its volume", "container", c.Name, "error", run.Output(end))
		}
		return unchecked(c, err)
	}
	var u unsaved
	if err := json.Unmarshal(out, &u); err != nil || !digestRe.MatchString(u.Digest) || u.Dirty < 0 || u.Unpushed < 0 || u.Stashes < 0 {
		return unchecked(c, errors.New("the check's answer can't be read"))
	}
	if u.Dirty+u.Unpushed+u.Stashes == 0 {
		return nil
	}
	return &wire.RemoveRefused{Reason: u.reason(), DiscardUnpushed: u.Digest + "@" + c.Name, Unpushed: u.Unpushed, Dirty: u.Dirty}
}

// unchecked is the refusal for a volume nobody could look into.
func unchecked(c agent.Container, err error) *wire.RemoveRefused {
	why := agent.TruncateRunes(agent.Redact(run.Output(err)), 300)
	sum := sha256.Sum256([]byte("unchecked " + c.Name))
	return &wire.RemoveRefused{Reason: "The station couldn't check what this session has that is on no remote (" + why + "). Removing it deletes its container's files for good.",
		DiscardUnpushed: hex.EncodeToString(sum[:]) + "@" + c.Name}
}

// reason says what would be lost, for the person.
func (u unsaved) reason() string {
	var parts []string
	for _, n := range []struct {
		n    int
		what string
	}{{u.Dirty, "uncommitted file"}, {u.Unpushed, "unpushed commit"}, {u.Stashes, "stashed change"}} {
		switch {
		case n.n == 1:
			parts = append(parts, "1 "+n.what)
		case n.n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", n.n, n.what))
		}
	}
	where := ""
	if n := len(u.Repositories); n > 0 {
		names := u.Repositories[:min(n, 3)]
		for i, name := range names {
			names[i] = agent.TruncateRunes(strings.Map(printable, name), 60)
		}
		where = " in " + strings.Join(names, ", ")
		if n > 3 {
			where += fmt.Sprintf(" and %d more", n-3)
		}
	}
	return "This session has " + strings.Join(parts, ", ") + where + ". None of it exists anywhere else: removing the session deletes it for good."
}

func printable(r rune) rune {
	if r < ' ' || r == 0x7f {
		return -1
	}
	return r
}

// Volumes are the names of the session volumes this user's Podman holds.
func (p *Podman) Volumes(ctx context.Context) ([]string, error) {
	out, err := p.podman(ctx, CallTimeout, nil, "volume", "ls", "--quiet", "--filter", "label="+label)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}
