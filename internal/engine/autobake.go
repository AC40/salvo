package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
)

// The first machine of an account starts without a Salvo image. Then Salvo
// builds the image in a process of its own, `salvo bake --auto`, that goes on
// when the command or the terminal ends. Its state is a file, so that
// `salvo ls`, `salvo doctor` and the app can show it, and so that a build
// that failed is tried again.

// ImageBuild is the state of one image build in the background.
type ImageBuild struct {
	Account  string `json:"account"`
	Location string `json:"location"`
	Arch     string `json:"arch"`
	// State is running, failed or done.
	State string `json:"state"`
	// Title is what a running build does now.
	Title   string    `json:"title,omitempty"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
	// Error and Hint say why the last try failed.
	Error string `json:"error,omitempty"`
	Hint  string `json:"hint,omitempty"`
	// Tries counts the builds that failed, and NextTry is when Salvo tries
	// again on its own.
	Tries   int        `json:"tries,omitempty"`
	NextTry *time.Time `json:"next_try,omitempty"`
	PID     int        `json:"pid,omitempty"`
}

// States of an ImageBuild.
const (
	BuildRunning = "running"
	BuildFailed  = "failed"
	BuildDone    = "done"
)

// buildLimit is longer than any build takes. After it, a process with the
// number of the build is another one.
const buildLimit = time.Hour

func buildFile(account, arch string) string {
	return filepath.Join(config.StateDir(), "builds", account+"-"+arch+".json")
}

func readBuild(path string) *ImageBuild {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var b ImageBuild
	if json.Unmarshal(data, &b) != nil || b.State == "" {
		return nil
	}
	if b.State == BuildRunning && (!pidAlive(b.PID) || time.Since(b.Started) > buildLimit) {
		// The computer went off, or somebody ended the process. The build
		// server has a deadline of its own.
		b.State, b.Error, b.Title, b.PID = BuildFailed, "The build was cut off.", "", 0
		b.Tries++
		next := b.Updated.Add(time.Minute)
		b.NextTry = &next
	}
	return &b
}

func (b *ImageBuild) save() {
	if data, err := json.MarshalIndent(b, "", "  "); err == nil {
		_ = flock.WriteFile(buildFile(b.Account, b.Arch), data, 0o600)
	}
}

// ImageBuilds are the builds that run or that failed, in a fixed order.
func ImageBuilds() []ImageBuild {
	files, _ := filepath.Glob(filepath.Join(config.StateDir(), "builds", "*.json"))
	sort.Strings(files)
	out := []ImageBuild{}
	for _, f := range files {
		if b := readBuild(f); b != nil && b.State != BuildDone {
			out = append(out, *b)
		}
	}
	return out
}

// startBake starts a build in the background, when none runs and the last
// failure is long enough ago. It returns whether a build runs now.
func (e *Engine) startBake(machine, account, location, arch string) bool {
	if e.Detach == nil {
		return false
	}
	if b := readBuild(buildFile(account, arch)); b != nil {
		if b.State == BuildRunning {
			return true
		}
		if b.State == BuildFailed && b.NextTry != nil && e.Now().Before(*b.NextTry) {
			return false
		}
	}
	if err := e.Detach("bake", "--auto", "--provider", account, "--location", location, "--arch", arch); err != nil {
		e.warn(machine, "Build it yourself, so that later starts are faster: salvo bake", "The build of the system image did not start: %v", err)
		return false
	}
	e.note(machine, "Salvo builds its system image in the background now, on a small server of its own. It takes a few minutes, happens once, and makes later starts faster and complete.")
	return true
}

// RetryBuilds starts the builds again that failed and that are due.
func (e *Engine) RetryBuilds() {
	for _, b := range ImageBuilds() {
		if _, ok := e.Cfg.Providers[b.Account]; !ok {
			_ = os.Remove(buildFile(b.Account, b.Arch))
			continue
		}
		if b.State == BuildFailed {
			e.startBake("", b.Account, b.Location, b.Arch)
		}
	}
}

// buildWaits is the time after the first, second, ... failure until the next
// try. The last one repeats.
var buildWaits = []time.Duration{2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}

// AutoBake is one try of a build in the background. It keeps the state file
// up to date.
func (e *Engine) AutoBake(ctx context.Context, account, location, arch string) error {
	path := buildFile(account, arch)
	b := ImageBuild{Account: account, Location: location, Arch: arch, State: BuildRunning, Title: "Starting", PID: os.Getpid(), Started: e.Now(), Updated: e.Now()}
	busy := false
	_ = flock.With(path, func() error {
		if old := readBuild(path); old != nil {
			busy = old.State == BuildRunning && old.PID != os.Getpid()
			b.Tries = old.Tries
		}
		if !busy {
			b.save()
		}
		return nil
	})
	if busy {
		return nil
	}

	report := e.Report
	e.Report = func(ev Event) {
		if ev.Kind == StepStart && ev.Title != b.Title {
			b.Title, b.Updated = ev.Title, e.Now()
			b.save()
		}
		report(ev)
	}
	defer func() { e.Report = report }()

	// Another computer, or the user, may have built it since the last try.
	_, p, err := e.Account(account)
	if err == nil {
		if list, lerr := p.Images(ctx, location); lerr != nil || pickImage(list, arch, location) == nil {
			_, err = e.Bake(ctx, account, location, arch)
		}
	}
	b.PID, b.Title, b.Updated = 0, "", e.Now()
	switch {
	case err == nil:
		b.State, b.Tries = BuildDone, 0
	default:
		b.State, b.Error, b.Hint = BuildFailed, userMessage(err), hintOf(err)
		wait := buildWaits[min(b.Tries, len(buildWaits)-1)]
		if runs := (bakeRuns{}); errors.As(err, &runs) {
			// Another computer builds it. That is not a failure of this one.
			wait = 10 * time.Minute
		} else {
			b.Tries++
		}
		next := e.Now().Add(wait)
		b.NextTry = &next
	}
	b.save()
	return err
}

// Line says what a build does, for people.
func (b ImageBuild) Line(now time.Time) string {
	if b.State == BuildRunning {
		what := b.Title
		if what == "" {
			what = "Starting"
		}
		return fmt.Sprintf("Salvo builds the system image for %s (%s, for %s).", b.Account, strings.ToLower(what[:1])+what[1:], Span(now.Sub(b.Started)))
	}
	when := "at the next start"
	if b.NextTry != nil && b.NextTry.After(now) {
		when = "after " + b.NextTry.Local().Format("15:04")
	}
	return fmt.Sprintf("The system image for %s did not build: %s Salvo tries again %s.", b.Account, sentence(b.Error), when)
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}
