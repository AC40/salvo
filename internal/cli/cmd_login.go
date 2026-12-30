package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/creack/pty"
	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/plain"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/tools"
)

func cmdLogin() *cobra.Command {
	var only []string
	var all bool
	c := &cobra.Command{
		Use:   "login [machine]",
		Short: "Finish the logins of a machine: Tailscale, GitHub, your agents",
		Long: `Finish the logins that only you can do. Salvo runs each login on the machine
and opens its link in the browser on this computer. Logins live on the
machine's volume, so you do each of them once, not at each start.

Salvo asks before it copies anything from this computer. It can copy your
GitHub logins (you choose which) and your git name. It never copies the login of a coding agent:
two computers that share one such login lock each other out.`,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			if !a.json && !isTTY(os.Stdin) {
				return config.Errf("Run it in a terminal.", "A login needs you: you approve it in the browser and sometimes type a code.")
			}
			return runLogin(ctx, name, only, !all && len(only) == 0)
		}),
	}
	c.Flags().StringSliceVar(&only, "tool", nil, "only this tool (repeat for more)")
	c.Flags().BoolVar(&all, "all", false, "also run the logins that are done already")
	return c
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-_]`)
var urlRE = regexp.MustCompile(`https://[^\s"'<>\x00-\x1f\x7f]+`)

// sniffer reads what a login prints and finds the link to open.
type sniffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	pattern *regexp.Regexp
	opened  map[string]bool
	onLink  func(url string)
}

func (s *sniffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	if s.buf.Len() > 64*1024 {
		rest := s.buf.Bytes()[s.buf.Len()-16*1024:]
		s.buf.Reset()
		s.buf.Write(rest)
	}
	text := ansiRE.ReplaceAllString(s.buf.String(), "")
	// Only complete lines: a link may still be growing.
	i := strings.LastIndexAny(text, "\r\n")
	if i < 0 {
		return len(p), nil
	}
	text = text[:i]
	var links []string
	if s.pattern != nil {
		for _, m := range s.pattern.FindAllStringSubmatch(text, -1) {
			if len(m) > 1 {
				links = append(links, m[1])
			}
		}
	} else {
		links = urlRE.FindAllString(text, -1)
	}
	for _, l := range links {
		l = strings.TrimRight(l, ".,)")
		if !safeLink(l) {
			continue
		}
		if !s.opened[l] && len(s.opened) < 2 {
			s.opened[l] = true
			s.onLink(l)
		}
	}
	return len(p), nil
}

// ptySession runs a command on the machine in a terminal and connects it to
// this terminal, so that the person can read codes and type answers. out
// also receives everything the command prints.
//
// With raw, this process has a terminal and passes each key on. Without, the
// input is lines from a program (the app), and Salvo plays the terminal:
// see termReply and lineKeys. The program can then also skip the login of
// tool: ptySession ends it and returns errSkipped.
func ptySession(ctx context.Context, t remote.Target, tool, command string, out io.Writer, raw bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var skipped atomic.Bool
	args := append(t.Args(true), "-t", command)
	c := exec.CommandContext(ctx, "ssh", args...)
	// The size must be right before ssh starts: ssh asks for it once, when
	// it opens the terminal on the server. Without a local terminal the
	// lines are very wide, so that a program does not break a long link.
	size := &pty.Winsize{Rows: 50, Cols: 1000}
	if raw {
		if ws, err := pty.GetsizeFull(os.Stdin); err == nil && ws.Cols > 0 {
			size = ws
		}
	}
	if v, err := strconv.Atoi(os.Getenv("SALVO_LOGIN_COLS")); err == nil && v > 20 {
		size.Cols = uint16(v)
	}
	ptmx, err := pty.StartWithSize(c, size)
	if err != nil {
		return err
	}
	defer ptmx.Close()
	var keys io.Writer = ptmx
	if raw {
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			for range winch {
				_ = pty.InheritSize(os.Stdin, ptmx)
			}
		}()
		if old, err := term.MakeRaw(int(os.Stdin.Fd())); err == nil {
			defer term.Restore(int(os.Stdin.Fd()), old)
		}
	} else {
		keys = &skipFilter{to: lineKeys{ptmx}, tool: tool, onSkip: func() {
			skipped.Store(true)
			cancel()
		}}
		out = io.MultiWriter(out, &termReply{to: ptmx, rows: int(size.Rows), cols: int(size.Cols)})
	}
	defer passInput(keys)()
	_, _ = io.Copy(out, ptmx)
	err = c.Wait()
	if skipped.Load() {
		return errSkipped
	}
	return err
}

// passInput copies the standard input to w until the returned function is
// called. The reader must stop with its login: a reader that stays would take
// the first key of the next login or question.
func passInput(w io.Writer) (stop func()) {
	in, err := cancelreader.NewReader(os.Stdin)
	if err != nil {
		return func() {}
	}
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(w, in); close(copied) }()
	return func() {
		if in.Cancel() {
			<-copied
		}
		_ = in.Close()
	}
}

// skipPrefix and a tool ID make the line with which the app skips the login
// that runs now. The line names the tool because it can arrive late: then it
// must not skip the login that comes next.
const skipPrefix = "salvo:skip "

// errSkipped says that the person skipped a login.
var errSkipped = errors.New("the login was skipped")

// skipFilter passes the lines of the app on to a login and takes out the
// lines that skip one.
type skipFilter struct {
	to     io.Writer
	tool   string
	onSkip func()
	line   []byte
}

func (f *skipFilter) Write(p []byte) (int, error) {
	f.line = append(f.line, p...)
	for {
		i := bytes.IndexByte(f.line, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := f.line[:i+1]
		f.line = f.line[i+1:]
		if tool, ok := strings.CutPrefix(strings.TrimSpace(string(line)), skipPrefix); ok {
			if tool == f.tool {
				f.onSkip()
			}
			continue
		}
		if _, err := f.to.Write(line); err != nil {
			return 0, err
		}
	}
}

// lineKeys turns the end of a line into the Return key. A terminal sends a
// carriage return for Return; a program that writes lines sends a line feed,
// and a login that reads single keys does not take that for Return.
type lineKeys struct{ w io.Writer }

func (k lineKeys) Write(p []byte) (int, error) {
	if _, err := k.w.Write(bytes.ReplaceAll(p, []byte("\n"), []byte("\r"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// cursorQuery is what a program prints to ask a terminal where the cursor is.
var cursorQuery = []byte("\x1b[6n")

// termReply answers the cursor question of a login when no terminal is
// there to do it. Programs such as gh ask before each prompt and read no
// key until the answer is in.
type termReply struct {
	to         io.Writer
	rows, cols int
	tail       []byte
}

func (r *termReply) Write(p []byte) (int, error) {
	data := append(r.tail, p...)
	for n := bytes.Count(data, cursorQuery); n > 0; n-- {
		// A program first moves the cursor to the far corner when it wants
		// the size, so the size is the right answer to both questions.
		_, _ = fmt.Fprintf(r.to, "\x1b[%d;%dR", r.rows, r.cols)
	}
	// Keep the start of a question that is cut in two.
	r.tail = r.tail[:0]
	for keep := len(cursorQuery) - 1; keep > 0; keep-- {
		if bytes.HasSuffix(data, cursorQuery[:keep]) {
			r.tail = append(r.tail, cursorQuery[:keep]...)
			break
		}
	}
	return len(p), nil
}

// readAnswer reads one line that the app sent as the answer to an "ask"
// line. It returns "" when the input is closed.
func readAnswer(ctx context.Context) string {
	in, err := cancelreader.NewReader(os.Stdin)
	if err != nil {
		return ""
	}
	defer in.Close()
	got := make(chan string, 1)
	go func() {
		var line []byte
		one := make([]byte, 1)
		for {
			n, err := in.Read(one)
			if n == 1 && one[0] == '\n' || err != nil {
				got <- strings.ToLower(strings.TrimSpace(string(line)))
				return
			}
			if n == 1 {
				line = append(line, one[0])
			}
		}
	}()
	select {
	case v := <-got:
		return v
	case <-ctx.Done():
		in.Cancel()
		return ""
	}
}

// askJSON puts a question to the app and waits for its answer: "yes", "no",
// or the IDs of the chosen options with commas between them. It returns
// errSkipped when the person skips the login instead.
func askJSON(ctx context.Context, ev loginEvent) (string, error) {
	ev.Kind = "ask"
	emitLogin(ev)
	for {
		answer := readAnswer(ctx)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		tool, skip := strings.CutPrefix(answer, skipPrefix)
		if !skip {
			return answer, nil
		}
		if tool == ev.Tool {
			return "", errSkipped
		}
	}
}

// emitSkipped tells the app that the person skipped a login.
func emitSkipped(machine, tool string) {
	emitLogin(loginEvent{Tool: tool, Kind: "skipped", Detail: "Do it later with: salvo login " + machine + " --tool " + tool})
}

// askTailscaleJoin asks whether a server of the user's own may join the
// tailnet with the stored Tailscale token.
func askTailscaleJoin(ctx context.Context, name string) (bool, error) {
	title := "Add " + name + " to your tailnet with your Tailscale token?"
	help := name + " can then reach the devices of your private network, as far as your Tailscale rules allow. Say no to approve it in the browser instead."
	if a.json {
		answer, err := askJSON(ctx, loginEvent{Tool: "tailscale", ID: "tailscale-join", Title: title, Help: help})
		return answer == "yes" || answer == "y", err
	}
	return confirm(title, help, true)
}

// loginInTerminal handles a login that needs a real terminal when the app
// drives Salvo: it asks the app to open one. It returns true when the login
// is dealt with here.
func loginInTerminal(ctx context.Context, machine string, t tools.Tool) bool {
	if !a.json || !t.LoginInTerminal {
		return false
	}
	command := "salvo login " + machine + " --tool " + t.ID
	// A skip is a no here.
	answer, _ := askJSON(ctx, loginEvent{Tool: t.ID, ID: "terminal",
		Title:  t.Title + " signs in inside a terminal",
		Help:   "Its sign-in is a list that you move through with the arrow keys. Salvo opens a terminal window for it.",
		Detail: command})
	if answer == "yes" || answer == "y" {
		emitLogin(loginEvent{Tool: t.ID, Kind: "moved", Detail: "Finish it in the terminal window."})
	} else {
		emitSkipped(machine, t.ID)
	}
	return true
}

// ghAccount is one GitHub login of the gh command on this computer.
type ghAccount struct {
	Login  string
	Active bool
	// OK is false when GitHub does not take the login any more.
	OK bool
}

// localGitHubAccounts lists the github.com logins of gh on this computer.
// gh can hold several, and one of them is the active one.
func localGitHubAccounts() []ghAccount {
	// gh ends with an error when one login is broken, and still prints the list.
	out, _ := exec.Command("gh", "auth", "status", "--hostname", "github.com", "--json", "hosts").Output()
	var st struct {
		Hosts map[string][]struct {
			Login  string `json:"login"`
			Active bool   `json:"active"`
			State  string `json:"state"`
		} `json:"hosts"`
	}
	if json.Unmarshal(out, &st) == nil && len(st.Hosts["github.com"]) > 0 {
		var res []ghAccount
		for _, h := range st.Hosts["github.com"] {
			res = append(res, ghAccount{Login: h.Login, Active: h.Active, OK: h.State == "success"})
		}
		return res
	}
	// An older gh does not print JSON: take the active login.
	if localGitHubToken("") == "" {
		return nil
	}
	text, _ := exec.Command("gh", "auth", "status", "--hostname", "github.com").CombinedOutput()
	login := ""
	if m := ghAccountRE.FindSubmatch(text); m != nil {
		login = string(m[1])
	}
	return []ghAccount{{Login: login, Active: true, OK: true}}
}

var ghAccountRE = regexp.MustCompile(`account (\S+)`)

// localGitHubToken returns the token of a gh login on this computer, or "".
// Without a name it is the active login.
func localGitHubToken(login string) string {
	args := []string{"auth", "token", "--hostname", "github.com"}
	if login != "" {
		args = append(args, "--user", login)
	}
	out, err := exec.Command("gh", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// githubChoice is what the person wants to copy: the usable logins, the ones
// that are chosen at the start, and the broken ones.
type githubChoice struct {
	usable []ghAccount
	broken []string
}

func githubLogins() githubChoice {
	var c githubChoice
	for _, acc := range localGitHubAccounts() {
		if acc.OK {
			c.usable = append(c.usable, acc)
		} else if acc.Login != "" {
			c.broken = append(c.broken, acc.Login)
		}
	}
	return c
}

// brokenNote tells the person about logins that GitHub does not take any more.
func (c githubChoice) brokenNote() string {
	if len(c.broken) == 0 {
		return ""
	}
	return "GitHub does not take the login " + strings.Join(c.broken, ", ") + " of this computer any more. Renew it here with: gh auth login"
}

// askEvent is the question for the app.
func (c githubChoice) askEvent(machine string) loginEvent {
	ev := loginEvent{Tool: "github", ID: "github-copy", Multiple: true,
		Title: "Use the GitHub login of this Mac?",
		Help:  "Salvo sends it over SSH to " + machine + ", and nowhere else. No browser, no code."}
	if len(c.usable) > 1 {
		ev.Title = "Use the GitHub logins of this Mac?"
		ev.Help = "Salvo sends them over SSH to " + machine + ", and nowhere else. No browser, no code. Change the active one there with: gh auth switch"
	}
	for _, acc := range c.usable {
		o := loginOption{ID: acc.Login, Label: acc.Login, Selected: true}
		if acc.Active && len(c.usable) > 1 {
			o.Detail = "active on this Mac"
		}
		ev.Options = append(ev.Options, o)
	}
	for _, login := range c.broken {
		ev.Options = append(ev.Options, loginOption{ID: login, Label: login, Disabled: true,
			Detail: "GitHub does not take this login any more. Renew it on this Mac: gh auth login"})
	}
	if len(c.usable) == 1 {
		ev.Detail = c.usable[0].Login
	}
	return ev
}

// pick turns the answer of the app into the logins to copy.
func (c githubChoice) pick(answer string) []ghAccount {
	switch answer {
	case "", "no", "n":
		return nil
	case "yes", "y":
		return c.usable
	}
	want := map[string]bool{}
	for _, id := range strings.Split(answer, ",") {
		want[strings.ToLower(strings.TrimSpace(id))] = true
	}
	var res []ghAccount
	for _, acc := range c.usable {
		if want[strings.ToLower(acc.Login)] {
			res = append(res, acc)
		}
	}
	return res
}

// copyGitHubLogins logs gh on the machine in with logins of this computer.
// The login that is active here is the active one there; when it is not in
// the list, the first one is. It returns the logins that arrived.
func copyGitHubLogins(ctx context.Context, t remote.Target, accounts []ghAccount, note func(string)) []string {
	// gh makes the newest login the active one, so the active one goes last.
	ordered := make([]ghAccount, 0, len(accounts))
	var active *ghAccount
	for i := range accounts {
		if accounts[i].Active && active == nil {
			active = &accounts[i]
		} else {
			ordered = append(ordered, accounts[i])
		}
	}
	if active == nil && len(ordered) > 0 {
		active, ordered = &ordered[0], ordered[1:]
	}
	if active != nil {
		ordered = append(ordered, *active)
	}
	var done []string
	for _, acc := range ordered {
		tok := localGitHubToken(acc.Login)
		if tok == "" {
			note("This computer has no token for " + acc.Login + ".")
			continue
		}
		script := "gh auth login --hostname github.com --git-protocol https --with-token"
		cmd := t.Command(ctx, "bash -lc "+remote.Quote(script), remote.Opts{Stdin: strings.NewReader(tok + "\n")})
		if out, err := cmd.CombinedOutput(); err != nil {
			note(strings.TrimSpace(acc.Login + ": that did not work (" + plain.Line(strings.TrimSpace(string(out))) + ")."))
			continue
		}
		done = append(done, acc.Login)
	}
	return done
}

func localGit(key string) string {
	out, err := exec.Command("git", "config", "--global", "--get", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// loginEvent is one JSON line of `salvo login --json`.
type loginEvent struct {
	Tool   string `json:"tool,omitempty"`
	Kind   string `json:"kind"` // start, output, link, ask, done, moved, skipped, failed, state
	Title  string `json:"title,omitempty"`
	Help   string `json:"help,omitempty"`
	Text   string `json:"text,omitempty"`
	URL    string `json:"url,omitempty"`
	Detail string `json:"detail,omitempty"`
	ID     string `json:"id,omitempty"` // of an "ask" line
	// Options are the things to choose from in an "ask" line. With Multiple
	// the person may choose more than one.
	Options  []loginOption `json:"options,omitempty"`
	Multiple bool          `json:"multiple,omitempty"`
}

// loginOption is one choice of an "ask" line.
type loginOption struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Detail   string `json:"detail,omitempty"`
	Selected bool   `json:"selected,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

func emitLogin(ev loginEvent) {
	data, _ := json.Marshal(map[string]any{"login": ev})
	fmt.Println(string(data))
}

// jsonWriter turns what a login prints into JSON events.
type jsonWriter struct{ tool string }

func (w jsonWriter) Write(p []byte) (int, error) {
	text := plain.Text(string(p))
	if strings.TrimSpace(text) != "" {
		emitLogin(loginEvent{Tool: w.tool, Kind: "output", Text: text})
	}
	return len(p), nil
}

// loginsToDo lists the logins to run. With only, these are the logins of the
// given tools, and before them the open logins that those tools need.
func loginsToDo(state []agentapi.Tool, only []string, openOnly bool) []tools.Tool {
	want := map[string]bool{}
	needed := map[string]bool{}
	for _, o := range only {
		want[o] = true
		if t, ok := tools.Get(o); ok {
			for _, need := range t.Needs {
				needed[need] = true
			}
		}
	}
	var first, todo []tools.Tool
	for _, s := range state {
		t, ok := tools.Get(s.ID)
		if !ok || t.Login == "" || !s.Installed {
			continue
		}
		open := s.LoggedIn == nil || !*s.LoggedIn
		switch {
		case needed[s.ID] && (open || want[s.ID]):
			first = append(first, t)
		case len(want) > 0 && !want[s.ID], openOnly && !open:
		default:
			todo = append(todo, t)
		}
	}
	return append(first, todo...)
}

// runLogin walks through the logins of a machine. With openOnly it does the
// logins that are still open; without, every login of the given tools.
func runLogin(ctx context.Context, name string, only []string, openOnly bool) error {
	for _, o := range only {
		if _, ok := tools.Get(o); !ok {
			return config.Errf("See the catalog: salvo tools", "Salvo does not know the tool %q.", o)
		}
	}
	srv, m, acc, err := ensureUp(ctx, name)
	if err != nil {
		return err
	}
	// After a first start the tools still install. A login needs its tool.
	if err := a.eng.WaitTools(ctx, name); err != nil {
		return err
	}
	box := a.eng.Dial(engine.DialSpec{Kind: acc.Kind, Machine: name, Server: srv})
	defer box.Close()
	userT := userTarget(name, m, srv, false)

	stop := startWork("Asking " + name + " which logins are open")
	state, err := a.eng.ToolState(ctx, name)
	stop()
	if err != nil {
		return err
	}
	byID := map[string]agentapi.Tool{}
	for _, s := range state {
		byID[s.ID] = s
	}
	todo := loginsToDo(state, only, openOnly)
	if len(todo) == 0 {
		if a.json {
			emitLogin(loginEvent{Kind: "state", Detail: "nothing to do"})
			a.out.Result(map[string]any{"machine": name, "tools": state})
			return nil
		}
		fmt.Println(" " + sOK.Render("✓") + " Every login of " + sBold.Render(name) + " is done.")
		return nil
	}

	if acc.Kind == provider.Fake {
		return pretendLogin(ctx, name, todo)
	}

	// expiryOff is true when Salvo turned off the key expiry of the machine in the tailnet.
	expiryOff := false
	didTailscale := false
	for _, t := range todo {
		didTailscale = didTailscale || t.ID == "tailscale"
	}
	loggedIn := func(id string) bool {
		s, ok := byID[id]
		return ok && s.LoggedIn != nil && *s.LoggedIn
	}
	setup := func() {
		// Services of one tool may need the login of another: run all setups again.
		_ = box.Run(ctx, engine.Script{Body: tools.SetupScript(engine.SetupToolIDs(m)), User: m.User})
	}
	recheck := func() {
		if st, err := a.eng.ToolState(ctx, name); err == nil {
			state = st
			for _, s := range st {
				byID[s.ID] = s
			}
		}
	}

	for i, t := range todo {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A tool that needs another tool's login waits for it.
		blocked := ""
		for _, need := range t.Needs {
			if !loggedIn(need) {
				if nt, ok := tools.Get(need); ok {
					blocked = nt.Title
				}
			}
		}
		if a.json {
			emitLogin(loginEvent{Tool: t.ID, Kind: "start", Title: t.LoginTitle, Help: t.LoginHelp})
		} else {
			fmt.Println(" " + sAccent.Bold(true).Render(fmt.Sprintf("%d/%d", i+1, len(todo))) + "  " + sBold.Render(t.LoginTitle))
		}
		if blocked != "" {
			msg := "It needs " + blocked + " first. Run `salvo login " + name + "` again after that."
			if a.json {
				emitLogin(loginEvent{Tool: t.ID, Kind: "skipped", Detail: msg})
			} else {
				fmt.Println("     " + sWarn.Render(msg))
			}
			continue
		}

		if loginInTerminal(ctx, name, t) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}

		done := false
		// GitHub: offer the login of this computer. A GitHub token is made to
		// be used on more than one computer, and nothing renews it.
		if t.ID == "github" {
			say := func(msg string) {
				if a.json {
					emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: msg + "\n"})
				} else {
					fmt.Println("     " + sWarn.Render(msg))
				}
			}
			choice := githubLogins()
			var picked []ghAccount
			switch {
			case len(choice.usable) == 0:
				if note := choice.brokenNote(); note != "" {
					say(note)
				}
			case a.json:
				answer, err := askJSON(ctx, choice.askEvent(name))
				if errors.Is(err, errSkipped) {
					emitSkipped(name, t.ID)
					continue
				}
				if err != nil {
					return err
				}
				picked = choice.pick(answer)
			case len(choice.usable) == 1:
				if note := choice.brokenNote(); note != "" {
					say(note)
				}
				title := "Use the GitHub login of this computer on " + name + "?"
				if l := choice.usable[0].Login; l != "" {
					title = "Use the GitHub login of this computer (" + l + ") on " + name + "?"
				}
				use, err := confirm(title, "Salvo sends the token over SSH to the machine. Say no to sign in with another account.", true)
				if err != nil {
					return err
				}
				if use {
					picked = choice.usable
				}
			default:
				if note := choice.brokenNote(); note != "" {
					say(note)
				}
				var opts []huh.Option[string]
				var chosen []string
				for _, acc := range choice.usable {
					label := acc.Login
					if acc.Active {
						label += "  (active on this computer)"
					}
					opts = append(opts, huh.NewOption(label, acc.Login))
					chosen = append(chosen, acc.Login)
				}
				err := form(huh.NewGroup(huh.NewMultiSelect[string]().
					Title("Which GitHub logins of this computer shall " + name + " get?").
					Description("Salvo sends the tokens over SSH to the machine. Press x or space to select. Select none to sign in with another account.").
					Options(opts...).Value(&chosen)))
				if err != nil {
					return err
				}
				picked = choice.pick(strings.Join(chosen, ","))
			}
			if len(picked) > 0 {
				if a.json {
					emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: "Copying to " + name + "...\n"})
				}
				got := copyGitHubLogins(ctx, userT, picked, say)
				if len(got) == 0 {
					say("Signing in by hand.")
				} else {
					done = true
				}
			}
		}
		// Tailscale: with an API token the machine joins without a click.
		if t.ID == "tailscale" {
			ts := tailscaleClient()
			if ts != nil && engine.IsExisting(m) {
				// Salvo did not make this server, so it asks before it gives
				// the server a place in the user's private network.
				join, err := askTailscaleJoin(ctx, name)
				if errors.Is(err, errSkipped) {
					emitSkipped(name, t.ID)
					continue
				}
				if err != nil {
					return err
				}
				if !join {
					ts = nil
				}
			}
			if ts != nil {
				ok, why := tailscaleJoin(ctx, ts, name, userT)
				switch {
				case ok:
					done, expiryOff = true, true
				case a.json:
					emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: "The Tailscale token did not work (" + why + "). Signing in by hand.\n"})
				default:
					fmt.Println("     " + sWarn.Render("The Tailscale token did not work ("+why+"). Signing in by hand."))
				}
			}
		}
		if !done {
			if !a.json && t.LoginHelp != "" {
				fmt.Println("     " + sDim.Render(t.LoginHelp))
				fmt.Println()
			}
			sn := &sniffer{pattern: t.OpenPattern, opened: map[string]bool{}, onLink: func(url string) {
				if a.json {
					emitLogin(loginEvent{Tool: t.ID, Kind: "link", URL: url})
				}
				openLink(url)
			}}
			var out io.Writer = io.MultiWriter(os.Stdout, sn)
			if a.json {
				out = io.MultiWriter(jsonWriter{t.ID}, sn)
			}
			err := ptySession(ctx, userT, t.ID, "bash -lc "+remote.Quote(tools.LoginCommand(t)), out, !a.json)
			if !a.json {
				fmt.Println()
			}
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, errSkipped) {
				emitSkipped(name, t.ID)
				continue
			}
		}
		if t.ID == "tailscale" && !expiryOff {
			if ts := tailscaleClient(); ts != nil && ts.DisableKeyExpiry(ctx, name) == nil {
				expiryOff = true
			}
		}
		if t.ID == "github" {
			// The name on commits: take it from this computer when the machine has none.
			gname, gmail := localGit("user.name"), localGit("user.email")
			if gname != "" && gmail != "" {
				script := `[ -n "$(git config --global user.email)" ] || { git config --global user.name ` + remote.Quote(gname) + `; git config --global user.email ` + remote.Quote(gmail) + `; }`
				_ = box.Run(ctx, engine.Script{Body: script, User: m.User})
			}
		}
		if t.ID == "t3" {
			// t3 pair only makes a token, and the app uses it a moment later.
			// Until then the server has no session for the app, so Salvo
			// remembers that the pairing ran.
			_ = box.Run(ctx, engine.Script{Body: `mkdir -p "$HOME/.t3" && touch "$HOME/.t3/.salvo-paired"`, User: m.User})
		}
		setup()
		recheck()
		ok := loggedIn(t.ID)
		switch {
		case a.json && ok:
			emitLogin(loginEvent{Tool: t.ID, Kind: "done", Detail: byID[t.ID].Detail})
		case a.json:
			emitLogin(loginEvent{Tool: t.ID, Kind: "failed"})
		case ok:
			line := "     " + sOK.Render("✓") + " " + t.Title + " is ready"
			if d := byID[t.ID].Detail; d != "" {
				line += sDim.Render("  " + d)
			}
			fmt.Println(line)
			fmt.Println()
		default:
			fmt.Println("     " + sWarn.Render("! "+t.Title+" is not logged in yet. Try again: salvo login "+name+" --tool "+t.ID))
			fmt.Println()
		}
	}

	engine.RememberTools(name, state)
	engine.UpdateState(name, func(st *engine.LocalState) {
		for _, s := range state {
			if s.ID == "tailscale" && s.Detail != "" {
				st.TailscaleName = s.Detail
			}
		}
	})
	if a.json {
		a.out.Result(map[string]any{"machine": name, "tools": state})
		return nil
	}
	fmt.Print(toolTable(state))
	if ts := byID["tailscale"]; didTailscale && !expiryOff && ts.LoggedIn != nil && *ts.LoggedIn {
		fmt.Println()
		fmt.Println("   " + sDim.Render("One thing is left for you: in the Tailscale admin page, turn on \"Disable key expiry\" for "+name+"."))
		fmt.Println("   " + sDim.Render("Without it the machine drops out of your tailnet after 180 days.  ") + sCode.Render("https://login.tailscale.com/admin/machines"))
		fmt.Println("   " + sDim.Render("Salvo can do this for you from now on: ") + sCode.Render("salvo tailscale"))
	}
	return nil
}

// pretendLogin plays the logins of a machine in the demo cloud: a code, a
// link, a short wait, done. It opens no browser and reaches no server.
func pretendLogin(ctx context.Context, name string, todo []tools.Tool) error {
	wait := func(times int) {
		select {
		case <-ctx.Done():
		case <-time.After(fake.Delay() * time.Duration(times)):
		}
	}
	for i, t := range todo {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		code := fmt.Sprintf("%s-%04d", strings.ToUpper(t.ID[:2])+"DE", 1000+i*1111)
		link := "https://example.com/device?code=" + code
		copied := false
		if a.json {
			emitLogin(loginEvent{Tool: t.ID, Kind: "start", Title: t.LoginTitle, Help: t.LoginHelp})
			wait(2)
			if loginInTerminal(ctx, name, t) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			if t.ID == "github" {
				demo := githubChoice{usable: []ghAccount{{Login: "octocat", Active: true, OK: true}, {Login: "octocat-work", OK: true}}, broken: []string{"octocat-old"}}
				answer, err := askJSON(ctx, demo.askEvent(name))
				if errors.Is(err, errSkipped) {
					emitSkipped(name, t.ID)
					continue
				}
				if err != nil {
					return err
				}
				copied = len(demo.pick(answer)) > 0
			}
		}
		if copied {
			emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: "This is the demo cloud. No real login happens.\nCopying to " + name + "...\n"})
			wait(3)
		} else if a.json {
			emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: "This is the demo cloud. No real login happens.\nOpen the page and enter this code: " + code + "\n"})
			emitLogin(loginEvent{Tool: t.ID, Kind: "link", URL: link})
			emitLogin(loginEvent{Tool: t.ID, Kind: "output", Text: "Waiting for the browser...\n"})
		} else {
			fmt.Println(" " + sAccent.Bold(true).Render(fmt.Sprintf("%d/%d", i+1, len(todo))) + "  " + sBold.Render(t.LoginTitle))
			fmt.Println("     " + sDim.Render("This is the demo cloud. No real login happens."))
			fmt.Println("     Open the page and enter this code: " + sBold.Render(code))
			fmt.Println("     " + sCode.Render(link))
		}
		if !copied && a.json {
			skip := make(chan struct{})
			stop := passInput(&skipFilter{to: io.Discard, tool: t.ID, onSkip: sync.OnceFunc(func() { close(skip) })})
			skipped := false
			select {
			case <-ctx.Done():
			case <-skip:
				skipped = true
			case <-time.After(fake.Delay() * 8):
			}
			stop()
			if skipped {
				emitSkipped(name, t.ID)
				continue
			}
		} else if !copied {
			wait(8)
		}
		_ = fake.New(fake.StatePath()).Update(func(w *fake.World) error {
			if st := w.Boxes[name]; st != nil {
				st.LoggedIn = append(st.LoggedIn, t.ID)
			}
			return nil
		})
		if a.json {
			emitLogin(loginEvent{Tool: t.ID, Kind: "done"})
		} else {
			fmt.Println("     " + sOK.Render("✓") + " " + t.Title + " is ready")
			fmt.Println()
		}
	}
	state, err := a.eng.ToolState(ctx, name)
	if err != nil {
		return err
	}
	if a.json {
		a.out.Result(map[string]any{"machine": name, "tools": state})
		return nil
	}
	fmt.Print(toolTable(state))
	return nil
}
