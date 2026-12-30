package container

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Spanwire/station/station/internal/agent"
)

// scpRe is an address as ssh's scp has it: git@host:owner/name.
var scpRe = regexp.MustCompile(`^[\w.-]+@([\w.-]+):([^/].*)$`)

// reachable is origin as a container without the machine's files and SSH keys reaches it: by https. Refused: a path on
// the machine, a transport helper, and whatever else has no https address.
func reachable(origin string) (string, error) {
	if m := scpRe.FindStringSubmatch(origin); m != nil && !strings.Contains(origin, "::") {
		return "https://" + m[1] + "/" + m[2], nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "ssh") {
		return "", fmt.Errorf("%w: a session in a container can clone from an https address only, and the folder's origin has none", agent.ErrRefused)
	}
	if u.Scheme == "ssh" {
		u.Host = u.Hostname() // the port is ssh's
	}
	u.Scheme, u.User = "https", nil
	return u.String(), nil
}
