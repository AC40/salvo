package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

// DownOptions change one `salvo down`.
type DownOptions struct {
	// Force stops the machine even when work is running, and deletes the
	// server even when the clean stop fails.
	Force bool
	// Reason goes into the session record.
	Reason string
}

// DownResult is what `salvo down` reports at the end.
type DownResult struct {
	Machine string `json:"machine"`
	// WasOff is true when no server ran.
	WasOff  bool                    `json:"was_off"`
	Session *agentapi.SessionRecord `json:"session,omitempty"`
	Seconds float64                 `json:"seconds"`
}

// workReasons are the kinds of activity that `salvo down` does not cut off
// without --force. A terminal that is only open is not one of them.
var workReasons = map[string]bool{agentapi.ReasonAgent: true, agentapi.ReasonCPU: true, agentapi.ReasonHold: true, agentapi.ReasonCustom: true}

// Billed returns the charged seconds and the cost of a session.
func Billed(b provider.Billing, start, end time.Time, hourly float64) (int, float64) {
	secs := end.Sub(start).Seconds()
	if secs < 0 {
		secs = 0
	}
	if b.Unit == provider.BillHour {
		hours := math.Ceil(secs/3600 - 1e-9)
		if hours < 1 {
			hours = 1
		}
		return int(hours * 3600), hours * hourly
	}
	if min := float64(b.MinSeconds); secs < min {
		secs = min
	}
	return int(math.Ceil(secs)), secs / 3600 * hourly
}

// busyCheckAge is how old the answer to "are you working?" may be when a stop
// goes on.
var busyCheckAge = 2 * time.Second

// Down stops a machine: a clean stop on the server, then the delete of the server.
func (e *Engine) Down(ctx context.Context, name string, o DownOptions) (*DownResult, error) {
	start := e.Now()
	m, acc, p, err := e.Machine(name)
	if err != nil {
		return nil, err
	}
	if IsExisting(m) {
		return e.downExisting(ctx, name, m, o)
	}
	if m.New {
		// Nothing of this computer runs under that name.
		return &DownResult{Machine: name, WasOff: true}, nil
	}
	// Before the state says that a stop runs.
	guess := e.remembered(name, m, acc.Kind)
	done, err := e.beginOp(name, "down")
	if err != nil {
		return nil, err
	}
	defer done()
	desc, _ := provider.Describe(acc.Kind)
	res := &DownResult{Machine: name}
	if o.Reason == "" {
		o.Reason = "salvo down"
	}

	// Ask the server what it does while the cloud says which server it is.
	// Only the answer of the server that the cloud names counts.
	type before struct {
		status *agentapi.Status
		at     time.Time
		recs   []agentapi.SessionRecord
	}
	srv, was, _, err := askServer(ctx, p, name, m, guess, nil, func(ctx context.Context, srv *provider.Server) (before, error) {
		box := e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv})
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var b before
		var wg sync.WaitGroup
		if !o.Force {
			wg.Go(func() {
				if st, err := box.Status(cctx); err == nil {
					b.status, b.at = st, time.Now()
				}
			})
		}
		// Sessions that ended on their own are on the volume. Read them
		// before the volume is unmounted.
		wg.Go(func() { b.recs, _ = box.Sessions(cctx) })
		wg.Wait()
		return b, nil
	})
	if errors.Is(err, provider.ErrNotFound) {
		res.WasOff = true
		UpdateState(name, func(st *LocalState) { st.Server, st.Status, st.Bootstrap = nil, nil, "" })
		return res, nil
	}
	if err != nil {
		return nil, err
	}

	box := e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv})
	defer box.Close()

	local := LoadState(name)
	// Its start was cut off before the server got the agent and the volume.
	// There is nothing to stop, only a server to delete.
	bare := was.status == nil && local.unfinished(srv)
	hourly, currency := 0.0, desc.Currency
	if local.Offer != nil && local.Offer.Type == srv.Type {
		hourly, currency = price(*local.Offer, srv.Spot), local.Offer.Currency
	}

	if !o.Force && !bare && time.Since(was.at) > busyCheckAge {
		// The cloud took its time. Work can have begun since the server
		// answered, so ask it again.
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if st, err := box.Status(cctx); err == nil {
			was.status = st
		}
		cancel()
	}
	if st := was.status; st != nil {
		e.noteSetup(name, m, st)
		if st.Billing.Hourly > 0 {
			hourly, currency = st.Billing.Hourly, st.Billing.Currency
		}
		if work := workOf(st); len(work) > 0 {
			return nil, config.Errf("Wait for it to finish, or stop anyway: salvo down "+name+" --force",
				"%s is working: %s.", name, strings.Join(work, "; ")).WithCode(config.CodeBusy)
		}
	}

	MergeLedger(was.recs)
	if err := e.step(name, "stop", "Stopping services and unmounting the volume|Stopped services and unmounted the volume", func(s *Step) error {
		if bare {
			s.Skip("the server never got ready, so nothing runs on it")
			return nil
		}
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if err := box.Stop(cctx, o.Reason); err != nil {
			if !o.Force {
				return config.Errf("Delete the server anyway: salvo down "+name+" --force. The volume's file system recovers from an unclean stop.",
					"The clean stop on the server failed: %v", err)
			}
			s.Skip("the clean stop failed, deleting the server anyway")
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if err := e.step(name, "delete", "Deleting the server|Deleted the server", func(s *Step) error {
		if err := p.DeleteServer(ctx, provider.ServerName(name), m.Location); err != nil {
			return err
		}
		s.Detail("the volume and the image stay")
		return nil
	}); err != nil {
		return nil, err
	}

	end := e.Now()
	billed, cost := Billed(desc.Billing, srv.Created, end, hourly)
	rec := agentapi.SessionRecord{
		Machine: name, Provider: string(acc.Kind), Type: srv.Type, Start: srv.Created, End: end,
		BilledSeconds: billed, Hourly: hourly, Cost: cost, Currency: currency, Reason: o.Reason, Spot: srv.Spot,
	}
	MergeLedger([]agentapi.SessionRecord{rec})
	res.Session = &rec
	UpdateState(name, func(st *LocalState) { st.Server, st.Status, st.Bootstrap, st.LastDown = nil, nil, "", end })
	res.Seconds = end.Sub(start).Seconds()
	return res, nil
}

// Keep tells a running machine not to stop itself for a while. duration is a
// Go duration such as "2h", or "off".
func (e *Engine) Keep(ctx context.Context, name, duration string) error {
	if m, ok := e.Cfg.Machines[name]; ok && IsExisting(m) {
		return config.Errf("", "%s is a server of your own. It never stops on its own, so there is nothing to keep.", name)
	}
	_, err := onRunning(ctx, e, name, func(ctx context.Context, _ *config.Machine, box Box) (struct{}, error) {
		err := box.Keep(ctx, duration)
		if err != nil {
			err = fmt.Errorf("the server did not take the request: %w", err)
		}
		return struct{}{}, err
	})
	return err
}
