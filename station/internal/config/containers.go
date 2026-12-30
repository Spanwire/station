package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
)

// Containers is how the station runs driven sessions in containers of their own (ADR 0065): set on this machine only.
type Containers struct {
	Podman string `json:"podman"` // podman, an absolute path
	// Memory is the most memory of one session's container, such as "8g"; empty means the station's default.
	Memory string `json:"memory,omitempty"`
	// Off starts new sessions on the machine again; those that began in a container go on there.
	Off bool `json:"off,omitempty"`
}

var memoryRe = regexp.MustCompile(`^[1-9][0-9]{0,6}[mg]$`)

// Check refuses a setting the station can't run containers with.
func (c Containers) Check() error {
	if !filepath.IsAbs(c.Podman) {
		return fmt.Errorf("containers.podman %q: an absolute path to podman", c.Podman)
	}
	if c.Memory != "" && !memoryRe.MatchString(c.Memory) {
		return fmt.Errorf("containers.memory %q: a number with m or g, such as 8g", c.Memory)
	}
	return nil
}

// Contains says whether new driven sessions run in containers.
func (c Config) Contains() bool { return c.Containers != nil && !c.Containers.Off }

// checkContainers refuses containers on a station whose sessions they would cut off.
func (c Config) checkContainers() error {
	if c.Containers == nil {
		return nil
	}
	if err := c.Containers.Check(); err != nil {
		return err
	}
	if !c.Contains() {
		return nil
	}
	if c.Approve {
		return errors.New("containers: a station set to approve serves its sessions' messages itself, which one in a container can't reach")
	}
	if u, err := url.Parse(c.URL); err == nil && c.URL != "" {
		if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
			return fmt.Errorf("containers: a session in a container can't reach Spanwire at %s, this machine's own address", c.URL)
		}
	}
	return nil
}

// SetContainers sets how sessions run in containers in the configuration file at path, changing no other field.
func SetContainers(path, home string, s Containers) error {
	return setAgent(path, home, "containers", false, s, func(c *Config) { c.Containers = &s })
}
