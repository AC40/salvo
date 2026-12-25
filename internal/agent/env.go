// Package agent is the logic of salvo-agent, the program that runs on each
// Salvo server. It mounts the volume as /home at boot, watches for activity,
// and deletes the server when it is idle.
//
// The package compiles on macOS so that the tests run there. For that it
// follows two rules:
//
//   - Every system program (mount, mkfs.ext4, systemctl, usermod, ...) runs
//     through the Runner interface, which tests replace.
//   - Every file path goes through Env.P, which puts a root prefix in front.
//     Tests point the prefix at a temporary folder.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// Version is set at build time:
//
//	-ldflags "-X github.com/AC40/salvo/internal/agent.Version=1.2.3"
var Version = "dev"

// UserID is the uid and gid of the machine's account. The image makes the
// account with this number, and the volume expects it.
const UserID = 1000

// Paths that agentapi does not name.
const (
	armFile       = agentapi.ConfigDir + "/arm.json"     // the Arm document, without secrets
	tuningFile    = agentapi.ConfigDir + "/agent.env"    // test and support settings, KEY=VALUE
	bootedFile    = agentapi.RunDir + "/booted"          // unix seconds of this boot
	stateFile     = agentapi.RunDir + "/state.json"      // what the watch loop knows
	runKeepFile   = agentapi.RunDir + "/user/keep-until" // the live keep time; the user may write it
	volumeNewFile = agentapi.RunDir + "/volume-new"      // this boot formatted the volume
	builderFile   = agentapi.RunDir + "/builder"         // this server builds an image
	prepareFile   = agentapi.RunDir + "/prepare-problem" // why prepare failed, one line
	stopFile      = agentapi.RunDir + "/stop.json"       // a stop is under way or done
	runSecrets    = agentapi.RunDir + "/secrets.json"    // copy of the secrets for a retry after the unmount
	setupFile     = agentapi.RunDir + "/setup.json"      // the install of the tools
	setupDir      = agentapi.RunDir + "/setup"           // its scripts and its log, root only
	deadlineFile  = agentapi.RunDir + "/deadline.json"   // when a build server deletes itself
	earlySSHPid   = "/run/salvo-early-sshd.pid"          // sshd of the first boot of a stock image
	bakedFile     = agentapi.ConfigDir + "/baked"        // the system packages are there
	leanFile      = agentapi.ConfigDir + "/lean"         // this image boots without cloud-init
	homeDir       = "/home"
	hostKeyName   = "ssh_host_ed25519_key"
	volumeSSHDir  = agentapi.StateDir + "/ssh"
	etcSSHDir     = "/etc/ssh"
)

// Runner runs system programs. The real one uses os/exec. Tests use a fake.
type Runner interface {
	// Run starts a program and waits for it. The result holds the exit
	// status. The error is not nil only when the program did not start or
	// did not end in time.
	Run(ctx context.Context, c Cmd) (Result, error)
}

// Cmd is one call of a program.
type Cmd struct {
	Name string
	Args []string
	// Env is added to the environment of the agent.
	Env []string
	// Timeout ends the program. 0 means 2 minutes.
	Timeout time.Duration
}

// Result is what a program left behind.
type Result struct {
	Stdout string
	Stderr string
	Code   int
}

// execRunner is the Runner for a real server.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, c Cmd) (Result, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	out, errb := capped{max: maxOutput}, capped{max: maxOutput}
	cmd.Stdout = &out
	cmd.Stderr = &errb
	// At the end of the time, end the children too: runuser starts the
	// user's script as a child, and a kill of runuser alone would leave a
	// script that hangs, one more each minute.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A program that leaves a child with our pipes open must not hold us up.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: errb.String()}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		res.Code = -1
		return res, fmt.Errorf("%s did not end within %s", c.Name, timeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.Code = ee.ExitCode()
		return res, nil
	}
	res.Code = -1
	return res, err
}

// maxOutput is the most that the agent keeps of what a program writes. A
// script of the user that writes without an end must not fill the memory of
// the server through the agent.
const maxOutput = 4 << 20

// capped is a buffer that drops what does not fit.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) String() string { return c.buf.String() }

// Tuning holds the times of the watch loop. A real server uses the defaults.
// Tests on a real server shorten them in /etc/salvo/agent.env.
type Tuning struct {
	// BootGrace is how long a fresh boot counts as activity.
	BootGrace time.Duration
	// SampleEvery is the time between two readings of CPU and memory.
	SampleEvery time.Duration
	// EvalEvery is the time between two decisions.
	EvalEvery time.Duration
	// StopFallback is how long the agent waits after `stop --no-delete`
	// before it deletes the server itself.
	StopFallback time.Duration
	// DryRun makes the watch loop log a due stop and do nothing.
	DryRun bool
}

func defaultTuning() Tuning {
	return Tuning{BootGrace: 10 * time.Minute, SampleEvery: 15 * time.Second, EvalEvery: time.Minute, StopFallback: 15 * time.Minute}
}

// Env is everything the agent touches outside its own memory.
type Env struct {
	// Root is put in front of every path. Empty on a real server.
	Root   string
	Runner Runner
	// HTTP talks to the metadata service and to the cloud API.
	HTTP *http.Client
	Now  func() time.Time
	// Sleep waits. Tests replace it so that retries cost no time.
	Sleep func(time.Duration)
	// Euid is the effective user ID of the process.
	Euid func() int
	// Chown changes the owner of a path. Tests replace it, because only
	// root may do that.
	Chown func(path string, uid, gid int) error
	// IsBlockDevice reports whether the path is a disk.
	IsBlockDevice func(path string) bool
	// Getenv reads the environment of the process.
	Getenv func(string) string
	// Start runs a program with the terminal of the caller attached. It is
	// for `hold` and for the hand-over to sudo, where the output belongs to
	// the person at the keyboard.
	Start func(argv []string) (Process, error)
	// Stream runs a program with a script on its standard input and hands
	// over each line of its output. It returns the exit status.
	Stream func(c Cmd, stdin string, onLine func(string)) (int, error)
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// projects are the working folders of the sessions of the last scan.
	projects map[string]project
}

// NewEnv returns the Env of a real server.
func NewEnv() *Env {
	return &Env{
		Runner: execRunner{},
		HTTP: &http.Client{
			Timeout: 30 * time.Second,
			// No proxy: the metadata service is link-local, and the
			// environment of a service must not redirect the delete call.
			Transport: &http.Transport{Proxy: nil, ResponseHeaderTimeout: 20 * time.Second},
		},
		Now:   time.Now,
		Sleep: time.Sleep,
		Euid:  os.Geteuid,
		Chown: os.Lchown,
		IsBlockDevice: func(path string) bool {
			fi, err := os.Stat(path)
			return err == nil && fi.Mode()&os.ModeDevice != 0 && fi.Mode()&os.ModeCharDevice == 0
		},
		Getenv: os.Getenv,
		Start:  startProcess,
		Stream: streamProcess,
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}
}

// P turns a path on the server into the path to open.
func (e *Env) P(path string) string {
	if e.Root == "" {
		return path
	}
	return filepath.Join(e.Root, path)
}

// run calls a program and returns its standard output. An exit status other
// than 0 is an error that names the program and shows what it wrote.
func (e *Env) run(name string, args ...string) (string, error) {
	return e.runCmd(Cmd{Name: name, Args: args})
}

func (e *Env) runCmd(c Cmd) (string, error) {
	res, err := e.Runner.Run(context.Background(), c)
	if err != nil {
		return res.Stdout, err
	}
	if res.Code != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if msg == "" {
			return res.Stdout, fmt.Errorf("%s ended with status %d", c.Name, res.Code)
		}
		return res.Stdout, fmt.Errorf("%s ended with status %d: %s", c.Name, res.Code, msg)
	}
	return res.Stdout, nil
}

// try calls a program and ignores a failure. It is for clean-up steps that
// may have nothing to do.
func (e *Env) try(name string, args ...string) {
	_, _ = e.run(name, args...)
}

// logf writes one line for the journal.
func (e *Env) logf(format string, args ...any) {
	fmt.Fprintf(e.Stderr, "salvo-agent: "+format+"\n", args...)
}

// tuning reads the times of the watch loop: the defaults, then
// /etc/salvo/agent.env, then the environment of the process. Both the watch
// loop and `status` call it, so that they agree.
func (e *Env) tuning() Tuning {
	t := defaultTuning()
	vals := map[string]string{}
	if f, err := os.Open(e.P(tuningFile)); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		f.Close()
	}
	get := func(key string) string {
		if e.Getenv != nil {
			if v := e.Getenv(key); v != "" {
				return v
			}
		}
		return vals[key]
	}
	dur := func(key string, into *time.Duration) {
		if d, err := time.ParseDuration(get(key)); err == nil && d > 0 {
			*into = d
		}
	}
	dur("SALVO_BOOT_GRACE", &t.BootGrace)
	dur("SALVO_SAMPLE_EVERY", &t.SampleEvery)
	dur("SALVO_EVAL_EVERY", &t.EvalEvery)
	dur("SALVO_STOP_FALLBACK", &t.StopFallback)
	if v := get("SALVO_DRY_RUN"); v != "" && v != "0" {
		t.DryRun = true
	}
	return t
}

// readJSON reads a JSON file into v.
func (e *Env) readJSON(path string, v any) error {
	b, err := os.ReadFile(e.P(path))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON writes v as JSON, through a temporary file, so that a reader
// never sees half a document.
func (e *Env) writeJSON(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return e.writeFile(path, append(b, '\n'), mode)
}

// writeFile replaces a file in one step.
func (e *Env) writeFile(path string, data []byte, mode os.FileMode) error {
	full := e.P(path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".salvo-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		// On the open file, not on its name: in a folder that the user may
		// write to, the name can point to another file by now.
		werr = tmp.Chmod(mode)
	}
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, full)
	}
	if werr != nil {
		os.Remove(name)
	}
	return werr
}

// mkdir makes a folder with exactly this mode, whatever the umask is.
func (e *Env) mkdir(path string, mode os.FileMode) error {
	full := e.P(path)
	if err := os.MkdirAll(full, mode); err != nil {
		return err
	}
	return os.Chmod(full, mode)
}

func (e *Env) exists(path string) bool {
	_, err := os.Stat(e.P(path))
	return err == nil
}

// readTrim reads a small file and cuts the white space around it.
func (e *Env) readTrim(path string) string {
	b, err := os.ReadFile(e.P(path))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// maxUserFile is the largest file that the agent reads from a folder that
// the user may write to.
const maxUserFile = 64 << 10

// readUserFile reads a small file from a folder that somebody other than
// root may write to. It takes a plain file only: a named pipe would block the
// watch loop for good, and a link to an endless device would fill the memory.
func (e *Env) readUserFile(path string) ([]byte, error) {
	f, err := os.OpenFile(e.P(path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a plain file", path)
	}
	return io.ReadAll(io.LimitReader(f, maxUserFile))
}

// isRoot reports whether the process may do everything.
func (e *Env) isRoot() bool { return e.Euid() == 0 }

func streamProcess(c Cmd, stdin string, onLine func(string)) (int, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(stdin)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.WaitDelay = 5 * time.Second
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			onLine(strings.TrimRight(sc.Text(), "\r"))
		}
		// A line that is too long must not block the program.
		_, _ = io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	_ = pw.Close()
	<-done
	if ctx.Err() != nil {
		return -1, fmt.Errorf("it did not end within %s", timeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// Process is a program that Start made.
type Process interface {
	Pid() int
	// Wait returns the exit status of the program.
	Wait() int
	Signal(os.Signal)
}

type osProcess struct{ cmd *exec.Cmd }

func startProcess(argv []string) (Process, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &osProcess{cmd: cmd}, nil
}

func (p *osProcess) Pid() int { return p.cmd.Process.Pid }

func (p *osProcess) Signal(s os.Signal) { _ = p.cmd.Process.Signal(s) }

func (p *osProcess) Wait() int {
	err := p.cmd.Wait()
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= 0 {
			return code
		}
		// Ended by a signal. Shells report 128 plus the signal number;
		// the number is not portable, so use the common one for "killed".
		return 137
	}
	return 1
}
