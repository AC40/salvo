package engine

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

// selfDeleteChecker is a provider that can tell whether a server may delete
// itself. On Azure that takes a role, and not every login may give one.
type selfDeleteChecker interface {
	SelfDestructReady(ctx context.Context, location string) (ready bool, why string, err error)
}

// selfDeleteProblem asks the cloud whether the server of a machine can delete
// itself. The question runs beside the start. The result is why it cannot, or
// "" when it can, when nobody knows, or when the machine never does.
func (e *Engine) selfDeleteProblem(ctx context.Context, m *config.Machine, p provider.Provider) *future[string] {
	return async(func() (string, error) {
		c, ok := p.(selfDeleteChecker)
		if !ok || (m.AlwaysOn && m.MaxHours == 0) {
			return "", nil
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		ready, why, err := c.SelfDestructReady(cctx, m.Location)
		if err != nil || ready {
			return "", err
		}
		// Prepare gives the role. Let the next start try it again, and not
		// only a day later: somebody may have given the right by then.
		_ = os.Remove(preparedFile(m.Provider, m.Location))
		return why, nil
	})
}

// warnSelfDelete tells the user, before anything costs money, that only they
// can stop the server.
func (e *Engine) warnSelfDelete(name string, problem *future[string], res *UpResult) {
	why, err := problem.get()
	if err != nil || why == "" {
		return
	}
	res.CannotStopItself = true
	res.Warnings = append(res.Warnings, why)
	e.warn(name, "Stop it yourself when you are done, or it keeps costing money: salvo down "+name,
		"%s cannot delete itself when it is idle. %s", name, why)
}

func preparedFile(account, location string) string {
	return filepath.Join(config.StateDir(), "prepared", account+"-"+location)
}
