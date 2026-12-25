// Package remote runs commands on a server over SSH. It uses the ssh program
// of the system, so that the user's SSH agent, config and hardware keys work
// as they do everywhere else.
package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/plain"
)

// Target is one login on one server.
type Target struct {
	Host string
	// User is the login. When it is not root, commands that need root run
	// through sudo (see Root).
	User string
	// KeyPath is the private key file. Empty means the SSH defaults.
	KeyPath string
	// KnownHosts is the file that pins the host key. Empty means: do not
	// check and do not record (for a builder that lives for minutes).
	KnownHosts string
	// HostKeyAlias is the name under which the key is pinned. A machine keeps
	// its host key on the volume, so the alias is the machine name and the
	// address may change from boot to boot.
	HostKeyAlias string
	// Pinned is true when KnownHosts must hold the key already. Without it,
	// ssh takes the key of a first contact and writes it to KnownHosts.
	Pinned bool
	// ControlDir enables connection sharing when set. The first command
	// opens the connection and the next ones reuse it.
	ControlDir string
	Port       int
	// connectWait is how long ssh tries one connection. 0 means 8 seconds.
	connectWait int
	// Config is true for a login through the user's own SSH config: Host
	// is a name from that config, and ssh picks the address, the port, the
	// key and the host key check as it does for the user. User may be empty.
	Config bool
}

// Opts changes how one command runs.
type Opts struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// TTY asks for a terminal on the server. Use it for commands that a
	// person types into.
	TTY bool
	// Root runs the command as root: directly when the login is root, with
	// sudo when it is not.
	Root bool
}

// Args builds the ssh arguments up to and including the destination.
func (t Target) Args(tty bool) []string {
	wait := t.connectWait
	if wait == 0 {
		wait = 8
	}
	a := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=" + strconv.Itoa(wait),
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=4",
		// ssh still reads the user's own config, and a line such as
		// "ForwardAgent yes" for every host would let root on this server
		// use the user's keys everywhere else.
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no",
	}
	if tty {
		a[1] = "BatchMode=no"
	} else {
		a = append(a, "-o", "ClearAllForwardings=yes")
	}
	if t.Config {
		if tty {
			a = append(a, "-t")
		} else {
			a = append(a, "-T")
		}
		if t.User != "" {
			return append(a, t.User+"@"+t.Host)
		}
		return append(a, t.Host)
	}
	if t.KeyPath != "" {
		a = append(a, "-i", t.KeyPath, "-o", "IdentitiesOnly=yes")
	}
	if t.KnownHosts == "" {
		a = append(a, "-o", "UserKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=no")
	} else {
		check := "accept-new"
		if t.Pinned {
			check = "yes"
		}
		a = append(a, "-o", "UserKnownHostsFile="+t.KnownHosts, "-o", "StrictHostKeyChecking="+check)
		if t.HostKeyAlias != "" {
			a = append(a, "-o", "HostKeyAlias="+t.HostKeyAlias)
		}
	}
	if t.ControlDir != "" {
		a = append(a,
			"-o", "ControlMaster=auto",
			"-o", "ControlPath="+filepath.Join(t.ControlDir, "%C"),
			"-o", "ControlPersist=60",
		)
	}
	if t.Port != 0 && t.Port != 22 {
		a = append(a, "-p", strconv.Itoa(t.Port))
	}
	if tty {
		a = append(a, "-t")
	} else {
		a = append(a, "-T")
	}
	user := t.User
	if user == "" {
		user = "root"
	}
	return append(a, user+"@"+t.Host)
}

// Quote makes one shell word of s.
func Quote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (t Target) wrap(cmd string, root bool) string {
	if root && t.User != "" && t.User != "root" {
		return "sudo -n sh -c " + Quote(cmd)
	}
	return cmd
}

// Command builds the exec.Cmd for a remote command without starting it.
func (t Target) Command(ctx context.Context, cmd string, o Opts) *exec.Cmd {
	args := append(t.Args(o.TTY), t.wrap(cmd, o.Root))
	c := exec.CommandContext(ctx, "ssh", args...)
	c.Stdin, c.Stdout, c.Stderr = o.Stdin, o.Stdout, o.Stderr
	return c
}

// Error is a remote command that ended with a failure.
type Error struct {
	Cmd    string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(plain.Text(e.Stderr))
	if msg == "" {
		return fmt.Sprintf("remote command failed: %v", e.Err)
	}
	if len(msg) > 600 {
		msg = "…" + msg[len(msg)-600:]
	}
	return fmt.Sprintf("remote command failed: %v: %s", e.Err, msg)
}

func (e *Error) Unwrap() error { return e.Err }

// Run runs a command and waits for it.
func (t Target) Run(ctx context.Context, cmd string, o Opts) error {
	errBuf := limited{max: maxOutput}
	if o.Stderr == nil {
		o.Stderr = &errBuf
	} else if !o.TTY {
		o.Stderr = io.MultiWriter(o.Stderr, &errBuf)
	}
	start := time.Now()
	err := t.Command(ctx, cmd, o).Run()
	trace(start, "ssh %s@%s: %.50q: %v", t.User, t.HostKeyAlias, cmd, err)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Error{Cmd: cmd, Stderr: errBuf.String(), Err: err}
	}
	return nil
}

// trace writes how long something took to standard error, when SALVO_TRACE is
// set. It is for finding slow steps. Commands hold no secrets: those go over
// standard input.
func trace(start time.Time, format string, a ...any) {
	if os.Getenv("SALVO_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "trace %s %6.2fs "+format+"\n", append([]any{time.Now().Format("15:04:05.000"), time.Since(start).Seconds()}, a...)...)
	}
}

// maxOutput is the most that Salvo takes from one command. A server that
// sends without an end must not fill the memory of this computer.
const maxOutput = 16 << 20

// limited is a buffer that fails when it is full. It does not embed the
// buffer: io.Copy would find its ReadFrom and go around the limit.
type limited struct {
	buf bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errors.New("the server sent too much")
	}
	return l.buf.Write(p)
}

func (l *limited) String() string { return l.buf.String() }

// Output runs a command and returns its standard output, without anything
// that a terminal would obey (see package plain).
func (t Target) Output(ctx context.Context, cmd string, o Opts) (string, error) {
	out := limited{max: maxOutput}
	o.Stdout = &out
	err := t.Run(ctx, cmd, o)
	return plain.Text(out.String()), err
}

// Upload writes the bytes from r to a file on the server, as root.
func (t Target) Upload(ctx context.Context, r io.Reader, path string, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp := path + ".salvo-upload"
	cmd := fmt.Sprintf("mkdir -p %s && cat > %s && chmod %o %s && mv -f %s %s",
		Quote(dir), Quote(tmp), mode.Perm(), Quote(tmp), Quote(tmp), Quote(path))
	return t.Run(ctx, cmd, Opts{Stdin: r, Root: true})
}

// UploadGzip writes a file that is gzip compressed in data, unpacked, as root.
// Every Linux has gzip, and a program is a third of its size on the way.
func (t Target) UploadGzip(ctx context.Context, data []byte, path string, mode os.FileMode) error {
	return t.Run(ctx, UnpackCommand(path, mode), Opts{Stdin: bytes.NewReader(data), Root: true})
}

// UnpackCommand is a shell command that reads gzip data from standard input
// and puts the content in place in one step.
func UnpackCommand(path string, mode os.FileMode) string {
	tmp := path + ".salvo-upload"
	return fmt.Sprintf("mkdir -p %s && gzip -dc > %s && chmod %o %s && mv -f %s %s",
		Quote(filepath.Dir(path)), Quote(tmp), mode.Perm(), Quote(tmp), Quote(tmp), Quote(path))
}

// answers waits until the SSH port says hello. A look costs almost nothing,
// so a new one starts every quarter of a second, also while older ones still
// wait: on a network that loses packets, one look can hang for seconds.
func (t Target) answers(ctx context.Context, deadline time.Time) bool {
	port := t.Port
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(t.Host, strconv.Itoa(port))
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	hello := make(chan struct{}, 1)
	look := func() {
		d := net.Dialer{Timeout: time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return
		}
		defer conn.Close()
		// The port can be open before sshd is there to answer.
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if n, _ := conn.Read(make([]byte, 4)); n > 0 {
			select {
			case hello <- struct{}{}:
			default:
			}
		}
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		go look()
		select {
		case <-hello:
			return true
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

// WaitReady waits until the server takes a login.
func (t Target) WaitReady(ctx context.Context, timeout time.Duration) error {
	_, err := t.WaitOutput(ctx, timeout, "true", nil)
	return err
}

// WaitOutput waits until the server takes a login, runs one command as root
// with it, and returns its output. A new connection takes about a second, so
// the first login does work at once. The command must be safe to run again.
func (t Target) WaitOutput(ctx context.Context, timeout time.Duration, cmd string, stdin []byte) (string, error) {
	deadline := time.Now().Add(timeout)
	if !t.Config {
		// The port answered a moment ago, so a connection that hangs is lost
		// on the way. A new one is faster than a long wait.
		t.connectWait = 4
	}
	var last error
	for {
		// Through the user's own SSH config the address may be behind a
		// proxy, so only ssh can tell.
		start := time.Now()
		ready := t.Config || t.answers(ctx, deadline)
		trace(start, "port 22 of %s answers: %v", t.HostKeyAlias, ready)
		if ready {
			cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			var in io.Reader
			if stdin != nil {
				in = bytes.NewReader(stdin)
			}
			out, err := t.Output(cctx, cmd, Opts{Stdin: in, Root: cmd != "true"})
			cancel()
			if err == nil {
				return out, nil
			}
			last = err
			// 255 is ssh itself. Any other status comes from the command, and
			// the login worked.
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() != 255 && ee.ExitCode() > 0 {
				return out, err
			}
		} else if ctx.Err() == nil && last == nil {
			last = errors.New("nothing answers on the SSH port")
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// Some failures are on this computer, and waiting does not help.
		for _, fatal := range []string{"too long for Unix domain socket", "Bad configuration option", "No such file or directory", "bad permissions", "UNPROTECTED PRIVATE KEY"} {
			if strings.Contains(last.Error(), fatal) {
				return "", fmt.Errorf("ssh cannot start on this computer: %w", last)
			}
		}
		if t.Pinned && strings.Contains(last.Error(), "Host key verification failed") {
			return "", fmt.Errorf("the server at %s shows another host key than the one that Salvo pinned: %w", t.Host, last)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the server at %s does not answer SSH after %s: %w", t.Host, timeout.Round(time.Second), last)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Pinned reports whether the file holds a host key for the alias. ssh can
// write the names in clear or hashed, as the user's own config says.
func Pinned(file, alias string) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(data)) {
		names, _, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(names, "#") || strings.HasPrefix(names, "@") {
			continue
		}
		if f := strings.Split(names, "|"); len(f) == 4 && f[1] == "1" {
			salt, err1 := base64.StdEncoding.DecodeString(f[2])
			want, err2 := base64.StdEncoding.DecodeString(f[3])
			mac := hmac.New(sha1.New, salt)
			mac.Write([]byte(alias))
			if err1 == nil && err2 == nil && hmac.Equal(mac.Sum(nil), want) {
				return true
			}
			continue
		}
		if slices.Contains(strings.Split(names, ","), alias) {
			return true
		}
	}
	return false
}

// Close ends the shared connection, when there is one.
func (t Target) Close() {
	if t.ControlDir == "" {
		return
	}
	args := t.Args(false)
	dest := args[len(args)-1]
	args = append(args[:len(args)-1], "-O", "exit", dest)
	_ = exec.Command("ssh", args...).Run()
}

// EnsureKey returns the public key for the private key at path, in
// authorized_keys format. It makes a new ed25519 key when the file is missing.
func EnsureKey(path, comment string) (line string, err error) {
	// Two first runs at the same time must not write two halves of two keys.
	_ = flock.With(path, func() error {
		line, err = ensureKey(path, comment)
		return nil
	})
	return line, err
}

func ensureKey(path, comment string) (string, error) {
	if pub, err := os.ReadFile(path + ".pub"); err == nil {
		if _, err := os.Stat(path); err == nil {
			return strings.TrimSpace(string(pub)), nil
		}
	}
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("%s exists but %s.pub is missing", path, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment
	if err := os.WriteFile(path+".pub", []byte(line+"\n"), 0o644); err != nil {
		return "", err
	}
	return line, nil
}
