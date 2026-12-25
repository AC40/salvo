package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const (
	// agentActiveFor is how long a coding agent counts as working after it
	// wrote to its transcript.
	agentActiveFor = 5 * time.Minute
	// maxSessions is the length of the list in the status.
	maxSessions = 20
)

// toolTitle is how a sentence names a tool.
var toolTitle = map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "opencode"}

// transcript is one session file that the scan found.
type transcript struct {
	Tool string
	// File is the file to read the working folder from.
	File string
	// Hint is a folder name that encodes the working folder (Claude Code).
	Hint    string
	ModTime time.Time
}

// findSessions looks for coding agent sessions below the user's home and
// returns the most recent ones, newest first.
func (e *Env) findSessions(home string, now time.Time) []agentapi.Session {
	var found []transcript
	found = append(found, e.scanClaude(home)...)
	found = append(found, e.scanCodex(home)...)
	found = append(found, e.scanOpencode(home)...)
	sort.SliceStable(found, func(i, j int) bool { return found[i].ModTime.After(found[j].ModTime) })
	if len(found) > maxSessions {
		found = found[:maxSessions]
	}
	out := []agentapi.Session{}
	projects := map[string]project{}
	for _, t := range found {
		// The working folder is read only for the few sessions that are
		// shown, so the scan stays cheap.
		out = append(out, agentapi.Session{
			Tool:       t.Tool,
			Project:    e.rememberProject(t, projects),
			LastActive: t.ModTime.UTC(),
			Active:     now.Sub(t.ModTime) < agentActiveFor,
		})
	}
	e.projects = projects
	return out
}

// project is the working folder of a session, as read from its file.
type project struct {
	Dir string
	// Guess is true when the file did not name the folder.
	Guess   bool
	ModTime time.Time
}

// rememberProject is projectOf with a memory for the watch loop. A session
// keeps the folder that its file names first, so a folder that was found
// stays. A file without one is read again when it has changed.
func (e *Env) rememberProject(t transcript, keep map[string]project) string {
	key := t.Tool + "\x00" + t.File
	p, ok := e.projects[key]
	if !ok || t.File == "" || (p.Guess && !p.ModTime.Equal(t.ModTime)) {
		dir, named := e.projectOf(t)
		p = project{Dir: dir, Guess: !named, ModTime: t.ModTime}
	}
	keep[key] = p
	return p.Dir
}

// agentReasons turns the active sessions into reasons, one per tool and
// folder.
func agentReasons(sessions []agentapi.Session, home string) []agentapi.Reason {
	var out []agentapi.Reason
	seen := map[string]bool{}
	for _, s := range sessions {
		if !s.Active || seen[s.Tool+"\x00"+s.Project] {
			continue
		}
		seen[s.Tool+"\x00"+s.Project] = true
		title := toolTitle[s.Tool]
		if title == "" {
			title = s.Tool
		}
		short := title + " is working"
		detail := short
		if s.Project != "" {
			detail += " in " + shortHome(s.Project, home)
		}
		out = append(out, agentapi.Reason{Kind: agentapi.ReasonAgent, Detail: detail, Short: short})
		if len(out) == 5 {
			break
		}
	}
	return out
}

// walkFiles calls fn for every regular file below root, down to maxDepth
// folders.
func (e *Env) walkFiles(root string, maxDepth int, skip map[string]bool, fn func(rel string, info fs.FileInfo)) {
	base := e.P(root)
	_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(path) <= len(base) {
			return nil
		}
		rel := strings.TrimPrefix(path[len(base):], string(filepath.Separator))
		if d.IsDir() {
			if skip[d.Name()] || strings.Count(rel, string(filepath.Separator)) >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			fn(filepath.ToSlash(rel), info)
		}
		return nil
	})
}

// scanClaude reads ~/.claude/projects/<encoded path>/<session>.jsonl. Files
// in deeper folders (subagents of a session) count for their session.
func (e *Env) scanClaude(home string) []transcript {
	root := home + "/.claude/projects"
	byKey := map[string]*transcript{}
	e.walkFiles(root, 4, nil, func(rel string, info fs.FileInfo) {
		if !strings.HasSuffix(rel, ".jsonl") {
			return
		}
		parts := strings.Split(rel, "/")
		if len(parts) < 2 {
			return
		}
		session := strings.TrimSuffix(parts[1], ".jsonl")
		key := parts[0] + "/" + session
		t := byKey[key]
		if t == nil {
			t = &transcript{Tool: "claude", Hint: parts[0]}
			byKey[key] = t
		}
		// The session's own file names the working folder.
		if len(parts) == 2 || t.File == "" {
			t.File = root + "/" + rel
		}
		if info.ModTime().After(t.ModTime) {
			t.ModTime = info.ModTime()
		}
	})
	return flatten(byKey)
}

// scanCodex reads ~/.codex/sessions/<year>/<month>/<day>/rollout-*.jsonl.
func (e *Env) scanCodex(home string) []transcript {
	root := home + "/.codex/sessions"
	var out []transcript
	e.walkFiles(root, 4, nil, func(rel string, info fs.FileInfo) {
		name := rel[strings.LastIndex(rel, "/")+1:]
		if strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl") {
			out = append(out, transcript{Tool: "codex", File: root + "/" + rel, ModTime: info.ModTime()})
		}
	})
	return out
}

// scanOpencode reads ~/.local/share/opencode. Old versions keep one JSON
// file per session, new versions one database. Any write below the folder
// counts as activity of the newest session.
func (e *Env) scanOpencode(home string) []transcript {
	root := home + "/.local/share/opencode"
	var sessions []transcript
	var newest time.Time
	skip := map[string]bool{"bin": true, "log": true, "snapshot": true, "node_modules": true, "tool-output": true, "cache": true}
	e.walkFiles(root, 4, skip, func(rel string, info fs.FileInfo) {
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		name := rel[strings.LastIndex(rel, "/")+1:]
		if strings.HasPrefix(rel, "storage/session/") && strings.HasPrefix(name, "ses_") && strings.HasSuffix(name, ".json") {
			sessions = append(sessions, transcript{Tool: "opencode", File: root + "/" + rel, ModTime: info.ModTime()})
		}
	})
	if newest.IsZero() {
		return nil
	}
	if len(sessions) == 0 {
		return []transcript{{Tool: "opencode", ModTime: newest}}
	}
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].ModTime.After(sessions[j].ModTime) })
	sessions[0].ModTime = newest
	return sessions
}

func flatten(m map[string]*transcript) []transcript {
	out := make([]transcript, 0, len(m))
	for _, t := range m {
		out = append(out, *t)
	}
	return out
}

// projectOf finds the working folder of a session, or "". named is true when
// the file itself says so.
func (e *Env) projectOf(t transcript) (dir string, named bool) {
	switch t.Tool {
	case "claude":
		if p := e.valueInHead(t.File, "cwd", 256<<10, false); p != "" {
			return p, true
		}
		// The folder name is the path with every slash turned into a
		// hyphen. That cannot be undone for a path with a hyphen, so take
		// it only when the folder exists.
		if p := strings.ReplaceAll(t.Hint, "-", "/"); strings.HasPrefix(p, "/") && e.exists(p) {
			return p, false
		}
	case "codex":
		// The first line describes the session.
		dir = e.valueInHead(t.File, "cwd", 1<<20, true)
	case "opencode":
		dir = e.valueInHead(t.File, "directory", 64<<10, false)
	}
	return dir, dir != ""
}

// valueInHead finds the first value of a key in the first bytes of a file, or
// in its first line. Most files name it at the very start, so it reads a
// little first and the rest only when it must.
func (e *Env) valueInHead(path, key string, limit int64, firstLine bool) string {
	for size := int64(16 << 10); ; size = limit {
		size = min(size, limit)
		head := e.readHead(path, size)
		full := int64(len(head)) < size || size == limit
		if firstLine {
			if i := bytes.IndexByte(head, '\n'); i >= 0 {
				head, full = head[:i], true
			}
		}
		if v := jsonStringIn(head, key); v != "" || full {
			return v
		}
	}
}

// readHead reads the first bytes of a file.
func (e *Env) readHead(path string, limit int64) []byte {
	if path == "" {
		return nil
	}
	f, err := os.Open(e.P(path))
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, limit))
	return b
}

// jsonStringIn finds the first `"key":"value"` in a piece of JSON text and
// returns the value. It does not parse the whole text, which may be cut off.
func jsonStringIn(data []byte, key string) string {
	needle := []byte(fmt.Sprintf("%q", key))
	for off := 0; ; {
		i := bytes.Index(data[off:], needle)
		if i < 0 {
			return ""
		}
		rest := bytes.TrimLeft(data[off+i+len(needle):], " \t")
		off += i + len(needle)
		if len(rest) == 0 || rest[0] != ':' {
			continue
		}
		rest = bytes.TrimLeft(rest[1:], " \t")
		if len(rest) == 0 || rest[0] != '"' {
			continue
		}
		// Find the closing quote, minding escapes.
		end := -1
		for j := 1; j < len(rest); j++ {
			if rest[j] == '\\' {
				j++
				continue
			}
			if rest[j] == '"' {
				end = j
				break
			}
		}
		if end < 0 {
			return ""
		}
		var s string
		if json.Unmarshal(rest[:end+1], &s) != nil || s == "" {
			continue
		}
		return s
	}
}
