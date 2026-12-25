package engine

// Asking a server and its cloud at the same time.
//
// To look at a machine takes two questions: the cloud says which server it
// has, and the server says how it is. One after the other they cost two waits
// for every command. Salvo remembers the server of its last look, so it asks
// that one while the cloud answers.
//
// The cloud decides all the same. Salvo throws the server's answer away
// unless the cloud names the very same server at the same address, and then
// asks the right one. So a list never shows a server that is gone.

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
)

// remembered is the server that Salvo may ask before the cloud has answered,
// or nil. Its host key must be pinned: the address of a server that was
// deleted can belong to somebody else by now, and the key tells them apart.
func (e *Engine) remembered(name string, m *config.Machine, kind provider.Kind) *provider.Server {
	st := LoadState(name)
	if kind != provider.Fake && (st.HostProof != "" || !remote.Pinned(config.KnownHostsPath(), HostAlias(name))) {
		// Without a key, or with one of a first contact that is not proven yet.
		return nil
	}
	if IsExisting(m) {
		return existingServer(name, m)
	}
	if m.New {
		// A server of that name is somebody else's (see errNotYours).
		return nil
	}
	if st.Op != nil || st.Server == nil || st.Server.PublicIP == "" || st.Bootstrap != "" {
		return nil
	}
	return st.Server
}

func sameServer(a, b *provider.Server) bool {
	// Azure and Google Cloud make the ID from the name, so a new server has
	// the ID of the old one.
	return a.ID == b.ID && a.Created.Equal(b.Created) && a.PublicIP == b.PublicIP && a.SSHPort == b.SSHPort && a.SSHUser == b.SSHUser
}

// askServer asks the cloud for the machine's server and calls fn with it. fn
// starts at once with the server that Salvo remembers, and again when the
// cloud names another one. fn must be harmless to repeat. known, when it is
// not nil, hears of the server as soon as the cloud has answered.
//
// err is the cloud's error, provider.ErrNotFound when there is no server.
// fnErr is the error of fn.
func askServer[T any](ctx context.Context, p provider.Provider, name string, m *config.Machine, guess *provider.Server,
	known func(*provider.Server), fn func(context.Context, *provider.Server) (T, error)) (srv *provider.Server, val T, fnErr, err error) {
	type answer struct {
		val T
		err error
	}
	early := make(chan answer, 1)
	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	if guess != nil {
		go func() {
			v, err := fn(ectx, guess)
			early <- answer{v, err}
		}()
	}
	cctx, stop := context.WithTimeout(ctx, 25*time.Second)
	srv, err = p.GetServer(cctx, provider.ServerName(name), m.Location)
	stop()
	if err == nil && known != nil {
		known(srv)
	}
	if guess != nil {
		same := err == nil && sameServer(guess, srv)
		if !same {
			cancel()
		}
		// Wait in any case, so that nothing of fn runs on.
		a := <-early
		if same {
			return srv, a.val, a.err, nil
		}
	}
	if err != nil {
		return nil, val, nil, err
	}
	val, fnErr = fn(ctx, srv)
	return srv, val, fnErr, nil
}

// glance is what one look at a running server brings back.
type glance struct {
	status   *agentapi.Status
	services []Service
	tools    []agentapi.Tool
}

// look asks a running server for its status, for its watched services and,
// when tools is set, for the state of its tools, all at the same time. It
// changes nothing: keepLook writes the answer down.
func (e *Engine) look(ctx context.Context, name string, m *config.Machine, acc *config.Account, srv *provider.Server, tools bool) (glance, error) {
	box := e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv})
	sctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tctx, stopTools := context.WithCancel(ctx)
	defer stopTools()
	var g glance
	var wg sync.WaitGroup
	wg.Go(func() {
		list, err := e.lookServices(sctx, box, m)
		if err != nil {
			list = unknownServices(m.Services)
		}
		g.services = list
	})
	if tools && !(IsExisting(m) && m.Existing.WatchOnly) {
		wg.Go(func() { g.tools = e.checkTools(tctx, box, m) })
	}
	st, err := box.Status(sctx)
	if err != nil {
		// Without a status the machine shows as unreachable. The rest is of no use.
		cancel()
		stopTools()
	}
	wg.Wait()
	g.status = st
	return g, err
}

// keepLook writes a look into the local state. A look that began before the
// machine was stopped says nothing about it any more.
func (e *Engine) keepLook(name string, m *config.Machine, srv *provider.Server, g glance, began time.Time) {
	st := g.status
	UpdateState(name, func(l *LocalState) {
		if IsExisting(m) && m.Existing.WatchOnly && l.Status != nil {
			// No agent keeps the history there, so the looks make it.
			st.History = addSample(l.Status.History, st, e.Now())
		}
		if g.tools != nil {
			st.Tools = g.tools
		} else if l.Status != nil && len(l.Status.Tools) > 0 && l.Server != nil {
			// The agent does not report tools. Those of the last full check stay.
			st.Tools = l.Status.Tools
		} else {
			st.Tools = l.Tools
		}
		if g.tools != nil {
			l.Tools = g.tools
		}
		if l.LastDown.After(began) {
			return
		}
		l.Services = g.services
		l.Status, l.StatusAt, l.Silent = st, e.Now(), time.Time{}
		if srv != nil {
			l.Server = srv
		}
		if st.Network.TailscaleName != "" {
			l.TailscaleName = st.Network.TailscaleName
		}
	})
}

// errOff is the answer to a question for a machine that does not run.
func errOff(name string) error {
	return config.Errf("Start it first: salvo up "+name, "%s is off.", name).WithCode(config.CodeOff)
}

// onRunning connects to a machine that is on, calls fn and returns its answer.
func onRunning[T any](ctx context.Context, e *Engine, name string, fn func(ctx context.Context, m *config.Machine, box Box) (T, error)) (T, error) {
	var none T
	m, acc, p, err := e.Machine(name)
	if err != nil {
		return none, err
	}
	if m.New {
		// A server of that name is somebody else's (see errNotYours).
		return none, errOff(name)
	}
	_, val, fnErr, err := askServer(ctx, p, name, m, e.remembered(name, m, acc.Kind), nil, func(ctx context.Context, srv *provider.Server) (T, error) {
		return fn(ctx, m, e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv}))
	})
	if errors.Is(err, provider.ErrNotFound) {
		return none, errOff(name)
	}
	if err != nil {
		return none, err
	}
	return val, fnErr
}
