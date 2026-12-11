package supervisor

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Spanwire/station/station/internal/agent"
)

// OrDirect is a Spawner that starts each process through the supervisor on socket when it answers at that moment,
// and in the station's own process only when it doesn't. A station that started before its supervisor answered
// (at boot) thus moves its sessions to the supervisor as soon as it does, instead of holding them itself until
// its next restart, which would end them.
func OrDirect(socket string, log *slog.Logger) agent.Spawner {
	return &orDirect{sv: Dial(socket), direct: agent.Direct(), socket: socket, log: log}
}

type orDirect struct {
	sv, direct agent.Spawner
	socket     string
	log        *slog.Logger
}

func (o *orDirect) Spawn(ctx context.Context, p agent.ProcSpec) (agent.Proc, error) {
	if _, err := o.sv.List(ctx); err == nil {
		return o.sv.Spawn(ctx, p)
	}
	o.log.Warn("no supervisor answers; this driven session ends when the station stops", "key", p.Key, "socket", o.socket)
	return o.direct.Spawn(ctx, p)
}

// Attach finds the process where it runs: in the station's own process, else at the supervisor.
func (o *orDirect) Attach(ctx context.Context, key string, afterSeq int64) (agent.Proc, error) {
	p, err := o.direct.Attach(ctx, key, afterSeq)
	if !errors.Is(err, agent.ErrUnknownProc) {
		return p, err
	}
	return o.sv.Attach(ctx, key, afterSeq)
}

// List lists the processes of both; the supervisor's only when it answers.
func (o *orDirect) List(ctx context.Context) ([]agent.ProcInfo, error) {
	out, _ := o.direct.List(ctx)
	held, err := o.sv.List(ctx)
	if err == nil {
		out = append(out, held...)
	}
	return out, nil
}
