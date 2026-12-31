package agent

import (
	"path/filepath"
	"time"
)

// Container is where a driven session runs that doesn't run on the machine (ADR 0065): a Podman container, and the
// volume of the same name that holds all the session keeps, its clone and its conversation.
type Container struct {
	Name string `json:"name"`
	// Data is the volume's folder on the machine. The session writes it, so the station opens files in it through the
	// package confined only, and never runs anything there.
	Data string `json:"data"`
	// Started is when its process was last started.
	Started time.Time `json:"started"`
	// UserToken: the session runs on the Claude token of the person who started it in Spanwire (Spanwire #721).
	UserToken bool `json:"userToken,omitempty"`
}

// ContainerProject is the folder a session works in, in its container.
const ContainerProject = "/session/project"

// ClaudeDir is Claude Code's configuration folder of the session, on the machine.
func (c Container) ClaudeDir() string { return filepath.Join(c.Data, "claude") }
