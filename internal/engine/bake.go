package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/image"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/tools"
)

// Bake builds the system image of an account for one architecture and
// deletes the older ones.
func (e *Engine) Bake(ctx context.Context, account, location, arch string) (*provider.Image, error) {
	acc, p, err := e.Account(account)
	if err != nil {
		return nil, err
	}
	if location == "" {
		location = acc.Location
	}
	if arch == "" {
		arch = provider.ArchAMD64
	}
	if !e.prepared(account, location) {
		if err := e.step("", "prepare", "Checking the network and the firewall|Checked the network and the firewall", func(s *Step) error {
			if err := p.Prepare(ctx, location); err != nil {
				return err
			}
			e.markPrepared(account, location)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	img, err := e.bake(ctx, bakeJob{account: account, location: location, arch: arch})
	if err == nil {
		// Whatever failed before in the background is settled now.
		_ = os.Remove(buildFile(account, arch))
	}
	return img, err
}

// bakeJob says which image to build.
type bakeJob struct {
	// machine is set when the build is part of `salvo up`, so that the events
	// carry the machine's name.
	machine                 string
	account, location, arch string
}

const (
	// builderLife is when a build server deletes itself, whatever happened to
	// the computer that started it. A build takes 3 to 5 minutes.
	builderLife = 25 * time.Minute
	// builderOld is the age at which a build server is a left-over.
	builderOld = 25 * time.Minute
)

// bakeRuns means that another build of the same image runs in the account.
type bakeRuns struct{ error }

func (b bakeRuns) Unwrap() error { return b.error }

// bake does the build.
func (e *Engine) bake(ctx context.Context, job bakeJob) (*provider.Image, error) {
	machine, account, location, arch := job.machine, job.account, job.location, job.arch
	acc, p, err := e.Account(account)
	if err != nil {
		return nil, err
	}
	builder := provider.BuilderName(arch)
	recipe := e.RecipeHash()

	// A builder that is still there is either another build that runs right
	// now, or the rest of one that broke.
	if old, err := p.GetServer(ctx, builder, location); err == nil {
		if old.Role != provider.RoleBuilder {
			return nil, config.Errf("Remove or rename that machine first.", "The server %s has the name of Salvo's build server, but it is the machine %q.", builder, old.Machine)
		}
		if e.Now().Sub(old.Created) < builderOld {
			return nil, bakeRuns{config.Errf("Wait for it to finish, then try again.",
				"Another image build runs in this account (started %d min ago).", int(e.Now().Sub(old.Created).Minutes()))}
		}
		if err := p.DeleteServer(ctx, builder, location); err != nil {
			return nil, fmt.Errorf("cannot remove the builder of an older build: %w", err)
		}
	} else if !errors.Is(err, provider.ErrNotFound) {
		return nil, err
	}

	keys, err := authorizedKeys()
	if err != nil {
		return nil, err
	}
	// On a cloud without an identity for servers, the build server gets the
	// API token for its deadline. So it proves its host key first, like every
	// new machine (see hostproof.go). No machine can have a name like this one.
	secrets, err := p.SelfDestructSecrets(ctx)
	if err != nil {
		return nil, err
	}
	host, proof := "builder_"+account+"_"+arch, ""
	userData := []byte(`{"role":"builder"}`)
	if len(secrets) > 0 {
		forgetHostKey(host)
		// Only this build knows the number, also when two run at once.
		proof = randomProof()
		userData, _ = json.Marshal(agentapi.Machine{Name: "builder-" + arch, Role: agentapi.RoleBuilder, HostProof: proof})
		defer forgetHostKey(host)
	}
	var srv *provider.Server
	// Whatever happens, the builder must go: it costs money.
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		if _, err := deleteOwn(cctx, p, srv, location); err != nil {
			e.warn(machine, "Run: salvo doctor --fix", "The build server %s is still there and costs money: %v", builder, err)
		}
	}

	if err := e.step(machine, "image.builder", "Starting a build server|Started a build server", func(s *Step) error {
		offers, err := e.Offers(ctx, account, location, 10*time.Minute)
		if err != nil {
			return err
		}
		// The image must fit the smallest server type that a machine may
		// use, so the build runs on the type with the smallest disk.
		cands := smallestDiskFirst(Candidates(acc.Kind, offers, Need{CPUs: 2, MemGB: 4}, arch, false))
		if len(cands) == 0 {
			return config.Errf("Try another location.", "%s has no %s server type in stock for the build.", location, arch)
		}
		var last error
		for _, c := range cands {
			got, err := p.CreateServer(ctx, provider.ServerSpec{
				Name: builder, Role: provider.RoleBuilder, Location: location, Type: c.Type, Arch: arch,
				AuthorizedKeys: keys, UserData: userData,
			})
			if err == nil {
				srv = got
				s.Detail("%s in %s", c.Type, location)
				return nil
			}
			last = err
			if !errors.Is(err, provider.ErrNoCapacity) {
				return err
			}
		}
		return last
	}); err != nil {
		// CreateServer cleans up after itself. A builder that is there now is
		// the one of another build that began at the same time.
		return nil, err
	}

	box := e.Dial(DialSpec{Kind: acc.Kind, Machine: host, Server: srv, Builder: true, Pin: len(secrets) > 0})
	defer box.Close()
	fail := func(err error) (*provider.Image, error) {
		cleanup()
		return nil, err
	}

	if err := e.step(machine, "image.ssh", "Waiting for the build server to boot|The build server booted", func(s *Step) error {
		// cloud-init still works at that time. The recipe waits for it: the
		// deadline of the server comes first.
		return box.WaitReady(ctx, 5*time.Minute)
	}); err != nil {
		return fail(err)
	}

	if e.AgentBinary != nil && e.AgentVersion != "" {
		if err := e.step(machine, "image.agent", "Copying the Salvo agent|Copied the Salvo agent", func(s *Step) error {
			bin, err := e.AgentBinary(arch)
			if err != nil {
				return err
			}
			if err := box.InstallAgent(ctx, bin); err != nil {
				return err
			}
			// Only a cloud that gives out a secret lets a build server delete
			// itself. On the others, the next build or `salvo doctor` finds it.
			if len(secrets) == 0 {
				return nil
			}
			if err := e.proveHost(ctx, box, "the build server", proof, "salvo bake"); err != nil {
				return err
			}
			if err := box.SetDeadline(ctx, agentapi.Arm{ServerID: srv.ID, Created: srv.Created, Secrets: secrets}, builderLife); err != nil {
				return fmt.Errorf("the build server did not take its deadline: %w", err)
			}
			s.Detail("the build server deletes itself after %d min at the latest", int(builderLife.Minutes()))
			return nil
		}); err != nil {
			return fail(err)
		}
	}

	if err := e.step(machine, "image.recipe", "Building the image|Built the image", func(s *Step) error {
		onLine := func(line string) {
			if strings.HasPrefix(line, "==> ") {
				s.Retitle("Building the image: %s", strings.TrimPrefix(line, "==> "))
			} else if strings.TrimSpace(line) != "" {
				s.Log(line)
			}
		}
		// The tools' system parts go to a file that the recipe runs before
		// its clean-up.
		if err := box.Upload(ctx, []byte(tools.SystemScript()), image.ExtraScriptPath, 0o700); err != nil {
			return err
		}
		env := map[string]string{"SALVO_EXTRA_PACKAGES": strings.Join(e.Cfg.Settings.Packages, " "), "SALVO_CLOUD": string(acc.Kind)}
		if err := box.Run(ctx, Script{Body: string(image.Script()), Env: env, OnLine: onLine}); err != nil {
			return config.Errf("Run it again: salvo bake. If it fails at the same place, the line above says why.",
				"The image build failed: %v", err)
		}
		return nil
	}); err != nil {
		return fail(err)
	}

	var img *provider.Image
	if err := e.step(machine, "image.capture", "Saving the image|Saved the image", func(s *Step) error {
		live := false
		if lc, ok := p.(provider.LiveCapturer); ok && lc.LiveCapture() {
			// The server keeps running, so its deadline can delete it at any
			// moment. A server that is off could not delete itself.
			if err := box.Run(ctx, Script{Body: image.FreezeScript}); err != nil {
				return err
			}
			live = true
		}
		if !live {
			if prep := p.CapturePrep(); prep != "" {
				// The command may end the connection, so its failure is not fatal.
				_ = box.Run(ctx, Script{Body: prep})
			}
		}
		box.Close()
		if !live {
			if err := p.StopServer(ctx, builder, location); err != nil {
				return err
			}
		}
		got, err := p.CaptureImage(ctx, builder, location, provider.ImageSpec{
			Name: provider.ImageName(arch, e.Now().UTC().Format("20060102-150405")), Arch: arch, Recipe: recipe, Live: live,
		})
		if err != nil {
			return err
		}
		img = got
		if got.SizeGB > 0 {
			s.Detail("%s GB", trimFloat(got.SizeGB))
		}
		return nil
	}); err != nil {
		return fail(err)
	}

	if err := e.step(machine, "image.cleanup", "Deleting the build server|Deleted the build server", func(s *Step) error {
		// Also when the user stops the command now, the server must go.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		if _, err := deleteOwn(dctx, p, srv, location); err != nil {
			return err
		}
		images, err := p.Images(ctx, location)
		if err != nil {
			return nil
		}
		old := 0
		for _, i := range images {
			if i.ID != img.ID && i.Arch == arch && i.Location == img.Location {
				if p.DeleteImage(ctx, i.ID) == nil {
					old++
				}
			}
		}
		if old > 0 {
			if old == 1 {
				s.Detail("and 1 older image")
			} else {
				s.Detail("and %d older images", old)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return img, nil
}
