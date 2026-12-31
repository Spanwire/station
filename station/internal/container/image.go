package container

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/run"
)

// BuildTimeout bounds building the image: it downloads about 300 MB.
const BuildTimeout = 20 * time.Minute

const repository = "localhost/spanwire-session"

//go:embed image
var files embed.FS

// Image is the image sessions' containers run: its tag is a digest of what it is built from, so each version of the
// station runs its own.
func Image() string {
	h := sha256.New()
	entries, _ := files.ReadDir("image")
	for _, e := range entries {
		data, _ := files.ReadFile("image/" + e.Name())
		fmt.Fprintf(h, "%s %d\n%s", e.Name(), len(data), data)
	}
	return repository + ":" + hex.EncodeToString(h.Sum(nil))[:12]
}

// Ensure makes sure that this machine can run sessions' containers and has their image, and builds it when it hasn't,
// writing what the build says to out (nil: nowhere).
func (p *Podman) Ensure(ctx context.Context, out io.Writer) error {
	if err := p.Check(ctx); err != nil {
		return err
	}
	if _, err := p.podman(ctx, CallTimeout, nil, "image", "exists", Image()); err == nil {
		return nil
	}
	if err := p.build(ctx, out); err != nil {
		return fmt.Errorf("building the sessions' image: %s", run.Output(err))
	}
	p.dropOld(ctx)
	return nil
}

func (p *Podman) build(ctx context.Context, out io.Writer) error {
	dir, err := os.MkdirTemp("", "spanwire-image-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	entries, err := files.ReadDir("image")
	if err != nil {
		return err
	}
	for _, e := range entries {
		data, err := files.ReadFile("image/" + e.Name())
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
			return err
		}
	}
	c := run.Cmd{Name: p.Command, Args: []string{"build", "--label", label, "--tag", Image(), dir}, Dir: "/", Env: userEnv()}
	if out != nil {
		c.Out, c.ErrOut = out, out
	}
	_, err = p.Run.Run(ctx, c)
	return err
}

// dropOld removes the images earlier versions of the station built; one a container still runs stays.
func (p *Podman) dropOld(ctx context.Context) {
	out, err := p.podman(ctx, CallTimeout, nil, "images", "--filter", "label="+label, "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return
	}
	for _, image := range strings.Fields(string(out)) {
		if strings.HasPrefix(image, repository+":") && image != Image() {
			if _, err := p.podman(ctx, CallTimeout, nil, "image", "rm", image); err != nil {
				p.Log.Info("an earlier image of sessions' containers stays", "image", image, "reason", run.Output(err))
			}
		}
	}
}
