package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/AC40/salvo/internal/engine"
)

// The look of Salvo in a terminal: quiet, aligned, one accent color.
var (
	accent = lipgloss.AdaptiveColor{Light: "#4f46e5", Dark: "#a5b4fc"}
	green  = lipgloss.AdaptiveColor{Light: "#15803d", Dark: "#4ade80"}
	amber  = lipgloss.AdaptiveColor{Light: "#b45309", Dark: "#fbbf24"}
	red    = lipgloss.AdaptiveColor{Light: "#b91c1c", Dark: "#f87171"}
	gray   = lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#9ca3af"}
	faint  = lipgloss.AdaptiveColor{Light: "#9ca3af", Dark: "#6b7280"}

	sAccent = lipgloss.NewStyle().Foreground(accent)
	sOK     = lipgloss.NewStyle().Foreground(green)
	sWarn   = lipgloss.NewStyle().Foreground(amber)
	sErr    = lipgloss.NewStyle().Foreground(red)
	sDim    = lipgloss.NewStyle().Foreground(gray)
	sFaint  = lipgloss.NewStyle().Foreground(faint)
	sBold   = lipgloss.NewStyle().Bold(true)
	sCode   = lipgloss.NewStyle().Foreground(accent)
)

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// isTTY reports whether f is a terminal.
func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func termWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 20 {
		return w
	}
	return 100
}

// secs formats a duration in seconds for the right edge of a step line.
func secs(s float64) string {
	switch {
	case s < 0.95:
		return ""
	case s < 90:
		return fmt.Sprintf("%.0f s", s)
	default:
		return fmt.Sprintf("%d min %02d s", int(s)/60, int(s)%60)
	}
}

// Printer shows engine events. In a terminal it draws one live line with a
// spinner and replaces it with a result line. Elsewhere it prints plain
// lines. With JSON it prints each event as one JSON line.
type Printer struct {
	out   io.Writer
	json  bool
	live  bool
	quiet bool

	mu      sync.Mutex
	current *engine.Event
	started time.Time
	lastLog string
	frame   int
	stop    chan struct{}
	done    chan struct{}
	// made is true after a step made a server.
	made bool
}

// NewPrinter makes the printer for a command.
func NewPrinter(out *os.File, asJSON bool) *Printer {
	return &Printer{out: out, json: asJSON, live: !asJSON && isTTY(out)}
}

// Event is the engine.Reporter.
func (p *Printer) Event(ev engine.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return
	}
	if p.json {
		data, _ := json.Marshal(map[string]any{"event": ev})
		fmt.Fprintln(p.out, string(data))
		return
	}
	switch ev.Kind {
	case engine.StepStart:
		if p.current == nil || p.current.Step != ev.Step {
			p.started = time.Now()
			p.lastLog = ""
		}
		e := ev
		p.current = &e
		if p.live {
			p.startSpinner()
			p.draw()
		}
	case engine.LogLine:
		p.lastLog = ev.Detail
		if p.live {
			p.draw()
		}
	case engine.StepDone:
		p.made = p.made || ev.Step == "server"
		p.finish(sOK.Render("✓"), ev)
	case engine.Ready:
		// For a machine that ran before, the end of the command says it all.
		if p.made {
			p.clear()
			fmt.Fprintln(p.out, " "+sOK.Render("●")+" "+sBold.Render(ev.Title)+sDim.Render(". You can work now: ")+sCode.Render(ev.Detail)+"  "+sFaint.Render(secs(ev.Seconds)))
		}
	case engine.StepSkip:
		p.finish(sDim.Render("–"), ev)
	case engine.StepFail:
		p.finish(sErr.Render("✗"), ev)
		if ev.Hint != "" {
			fmt.Fprintln(p.out, "   "+sDim.Render(ev.Hint))
		}
	case engine.Note:
		p.clear()
		fmt.Fprintln(p.out, " "+sAccent.Render("›")+" "+ev.Detail)
	case engine.Warn:
		p.clear()
		fmt.Fprintln(p.out, " "+sWarn.Render("!")+" "+ev.Detail)
		if ev.Hint != "" {
			fmt.Fprintln(p.out, "   "+sDim.Render(ev.Hint))
		}
	}
}

func (p *Printer) finish(mark string, ev engine.Event) {
	p.clear()
	p.current = nil
	line := " " + mark + " " + ev.Title
	if t := secs(ev.Seconds); t != "" {
		line += "  " + sFaint.Render(t)
	}
	// The detail goes on the same line when it fits, else below it.
	if ev.Detail == "" {
		fmt.Fprintln(p.out, line)
		return
	}
	if !p.live || lipgloss.Width(line)+2+lipgloss.Width(ev.Detail) <= termWidth() {
		head := " " + mark + " " + ev.Title + "  " + sDim.Render(ev.Detail)
		if t := secs(ev.Seconds); t != "" {
			head += "  " + sFaint.Render(t)
		}
		fmt.Fprintln(p.out, head)
		return
	}
	fmt.Fprintln(p.out, line)
	for _, l := range wrap(ev.Detail, termWidth()-4) {
		fmt.Fprintln(p.out, "   "+sDim.Render(l))
	}
}

// wrap breaks text into lines of at most width characters, at spaces.
func wrap(text string, width int) []string {
	if width < 20 {
		width = 20
	}
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// clip shortens text to width characters, with an ellipsis.
func clip(text string, width int) string {
	r := []rune(text)
	if width < 4 || len(r) <= width {
		return text
	}
	return string(r[:width-1]) + "…"
}

// tilde writes a path under the home folder with a leading ~.
func tilde(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(path, home+"/") {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

func (p *Printer) clear() {
	if p.live {
		fmt.Fprint(p.out, "\r\033[K")
	}
}

func (p *Printer) draw() {
	if p.current == nil {
		return
	}
	line := " " + sAccent.Render(spinFrames[p.frame%len(spinFrames)]) + " " + p.current.Title
	if t := secs(time.Since(p.started).Seconds()); t != "" {
		line += "  " + sFaint.Render(t)
	}
	if p.lastLog != "" {
		room := termWidth() - lipgloss.Width(line) - 4
		if room > 12 {
			log := p.lastLog
			if len(log) > room {
				log = log[:room-1] + "…"
			}
			line += "  " + sFaint.Render(log)
		}
	}
	fmt.Fprint(p.out, "\r\033[K"+line)
}

func (p *Printer) startSpinner() {
	if p.stop != nil {
		return
	}
	p.stop, p.done = make(chan struct{}), make(chan struct{})
	go func(stop, done chan struct{}) {
		defer close(done)
		t := time.NewTicker(90 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p.mu.Lock()
				p.frame++
				p.draw()
				p.mu.Unlock()
			}
		}
	}(p.stop, p.done)
}

// Close stops the spinner and clears the live line.
func (p *Printer) Close() {
	p.mu.Lock()
	stop, done := p.stop, p.done
	p.stop, p.done = nil, nil
	p.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	p.mu.Lock()
	p.clear()
	p.current = nil
	p.mu.Unlock()
}

// Pause hides the live line while something else writes to the terminal,
// for example a prompt. The returned function shows it again.
func (p *Printer) Pause() func() {
	p.mu.Lock()
	p.clear()
	was := p.quiet
	p.quiet = true
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		p.quiet = was
		p.mu.Unlock()
	}
}

// Result prints the final document of a command in JSON mode.
func (p *Printer) Result(v any) {
	data, _ := json.Marshal(map[string]any{"result": v})
	fmt.Fprintln(p.out, string(data))
}

// table lays out rows in columns. Cells may hold color codes.
func table(rows [][]string, gap int) string {
	if len(rows) == 0 {
		return ""
	}
	widths := make([]int, len(rows[0]))
	for _, r := range rows {
		for i, c := range r {
			if i < len(widths) {
				if w := lipgloss.Width(c); w > widths[i] {
					widths[i] = w
				}
			}
		}
	}
	var sb strings.Builder
	for _, r := range rows {
		for i, c := range r {
			sb.WriteString(c)
			if i < len(r)-1 {
				sb.WriteString(strings.Repeat(" ", widths[i]-lipgloss.Width(c)+gap))
			}
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// spark draws values as a row of small bars. max 0 means the largest value.
func spark(values []float64, max float64) string {
	bars := []rune("▁▂▃▄▅▆▇█")
	if max <= 0 {
		for _, v := range values {
			if v > max {
				max = v
			}
		}
	}
	if max <= 0 {
		return strings.Repeat("▁", len(values))
	}
	out := make([]rune, len(values))
	for i, v := range values {
		n := int(v / max * float64(len(bars)-1))
		if n < 0 {
			n = 0
		}
		if n >= len(bars) {
			n = len(bars) - 1
		}
		if v > 0 && n == 0 {
			n = 1
		}
		out[i] = bars[n]
	}
	return string(out)
}

func stateDot(state string) string {
	switch state {
	case engine.StateRunning:
		return sOK.Render("●")
	case engine.StateStarting, engine.StateStopping:
		return sWarn.Render("◐")
	case engine.StateUnreachable, engine.StateError:
		return sErr.Render("●")
	}
	return sFaint.Render("○")
}

// plural gives "1 session" or "3 sessions".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func needLook(n int) string {
	if n == 1 {
		return "1 thing needs a look."
	}
	return fmt.Sprintf("%d things need a look.", n)
}
