package agent

import (
	"fmt"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

func TestFindSessions(t *testing.T) {
	te := newTestEnv(t)
	now := te.clock.Now()
	home := "/home/robin"
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	// Claude Code: the working folder is inside the lines of the file.
	te.writeAt(home+"/.claude/projects/-home-robin-dev-my-app/1111.jsonl",
		`{"type":"summary","summary":"x"}`+"\n"+`{"type":"user","cwd":"/home/robin/dev/my-app","sessionId":"1111"}`+"\n", ago(2*time.Minute))
	// An older session of the same project.
	te.writeAt(home+"/.claude/projects/-home-robin-dev-my-app/0000.jsonl",
		`{"type":"user","cwd":"/home/robin/dev/my-app"}`+"\n", ago(3*time.Hour))
	// A subagent writes into a folder of its session. That counts for the
	// session.
	te.writeAt(home+"/.claude/projects/-home-robin-work/2222.jsonl",
		`{"type":"user","cwd":"/home/robin/work"}`+"\n", ago(40*time.Minute))
	te.writeAt(home+"/.claude/projects/-home-robin-work/2222/subagents/agent-a.jsonl",
		`{"type":"assistant"}`+"\n", ago(1*time.Minute))
	// No cwd in the file: the folder name is the only hint, and it is used
	// only when the folder exists.
	te.writeAt(home+"/.claude/projects/-home-robin-plain/3333.jsonl", `{"type":"summary"}`+"\n", ago(50*time.Minute))
	te.write(home+"/plain/.keep", "")
	te.writeAt(home+"/.claude/projects/-home-robin-gone-away/4444.jsonl", `{"type":"summary"}`+"\n", ago(55*time.Minute))
	// Not a transcript.
	te.writeAt(home+"/.claude/projects/-home-robin-work/notes.txt", "x", ago(time.Second))

	// Codex: the working folder is in the first line.
	te.writeAt(home+"/.codex/sessions/2026/12/16/rollout-2026-12-16T11-00-00-abc.jsonl",
		`{"timestamp":"2026-12-16T11:00:00Z","type":"session_meta","payload":{"id":"abc","cwd":"/home/robin/dev/api","originator":"codex_cli"}}`+"\n"+
			`{"type":"event","payload":{"cwd":"/somewhere/else"}}`+"\n", ago(4*time.Minute))
	te.writeAt(home+"/.codex/sessions/2026/12/01/rollout-old.jsonl",
		`{"type":"session_meta","payload":{"cwd":"/home/robin/old \"quoted\""}}`+"\n", ago(15*24*time.Hour))
	te.writeAt(home+"/.codex/sessions/2026/12/16/other.json", "{}", ago(time.Second))

	// opencode: one JSON file per session; a write anywhere below the
	// folder counts for the newest session.
	te.writeAt(home+"/.local/share/opencode/storage/session/proj1/ses_a.json",
		`{"id":"ses_a","directory":"/home/robin/dev/site","title":"x"}`, ago(20*time.Minute))
	te.writeAt(home+"/.local/share/opencode/storage/message/ses_a/msg_1.json", `{}`, ago(6*time.Minute))
	te.writeAt(home+"/.local/share/opencode/log/today.log", "noise", ago(time.Second))

	got := te.findSessions(home, now)
	type row struct {
		tool, project string
		active        bool
		age           time.Duration
	}
	want := []row{
		{"claude", "/home/robin/work", true, 1 * time.Minute},
		{"claude", "/home/robin/dev/my-app", true, 2 * time.Minute},
		{"codex", "/home/robin/dev/api", true, 4 * time.Minute},
		{"opencode", "/home/robin/dev/site", false, 6 * time.Minute},
		{"claude", "/home/robin/plain", false, 50 * time.Minute},
		{"claude", "", false, 55 * time.Minute},
		{"claude", "/home/robin/dev/my-app", false, 3 * time.Hour},
		{"codex", `/home/robin/old "quoted"`, false, 15 * 24 * time.Hour},
	}
	if len(got) != len(want) {
		t.Fatalf("found %d sessions, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Tool != w.tool || g.Project != w.project || g.Active != w.active || now.Sub(g.LastActive) != w.age {
			t.Errorf("session %d = %s %q active=%v age=%v, want %+v", i, g.Tool, g.Project, g.Active, now.Sub(g.LastActive), w)
		}
	}

	reasons := agentReasons(got, home)
	wantReasons := []string{"Claude Code is working in ~/work", "Claude Code is working in ~/dev/my-app", "Codex is working in ~/dev/api"}
	if len(reasons) != len(wantReasons) {
		t.Fatalf("reasons = %+v", reasons)
	}
	for i, r := range reasons {
		if r.Kind != agentapi.ReasonAgent || r.Detail != wantReasons[i] {
			t.Errorf("reason %d = %+v, want %q", i, r, wantReasons[i])
		}
	}
}

func TestFindSessionsEdges(t *testing.T) {
	te := newTestEnv(t)
	now := te.clock.Now()
	// No folders at all.
	if got := te.findSessions("/home/nobody", now); got == nil || len(got) != 0 {
		t.Errorf("no folders = %#v, want an empty list", got)
	}
	// The list is cut to the 20 most recent.
	for i := 0; i < 30; i++ {
		te.writeAt(fmt.Sprintf("/home/u/.codex/sessions/2026/12/16/rollout-%02d.jsonl", i),
			`{"payload":{"cwd":"/p"}}`+"\n", now.Add(-time.Duration(i)*time.Hour))
	}
	got := te.findSessions("/home/u", now)
	if len(got) != maxSessions {
		t.Fatalf("len = %d, want %d", len(got), maxSessions)
	}
	if now.Sub(got[0].LastActive) != 0 || now.Sub(got[19].LastActive) != 19*time.Hour {
		t.Errorf("not the most recent: first %v, last %v", got[0].LastActive, got[19].LastActive)
	}
	// Exactly 5 minutes old is not active any more.
	te.writeAt("/home/v/.codex/sessions/2026/12/16/rollout-a.jsonl", "{}\n", now.Add(-5*time.Minute))
	te.writeAt("/home/v/.codex/sessions/2026/12/16/rollout-b.jsonl", "{}\n", now.Add(-5*time.Minute+time.Second))
	got = te.findSessions("/home/v", now)
	if len(got) != 2 || !got[0].Active || got[1].Active {
		t.Errorf("5 minute edge = %+v", got)
	}
	// opencode with a database and no session files.
	te.writeAt("/home/w/.local/share/opencode/opencode.db-wal", "x", now.Add(-time.Minute))
	got = te.findSessions("/home/w", now)
	if len(got) != 1 || got[0].Tool != "opencode" || !got[0].Active || got[0].Project != "" {
		t.Errorf("opencode database = %+v", got)
	}
}

func TestJSONStringIn(t *testing.T) {
	for in, want := range map[string]string{
		`{"cwd":"/a/b"}`:                         "/a/b",
		`{"cwd": "/a b/c"}`:                      "/a b/c",
		`{"x":{"cwd":"/with \"quote\""}}`:        `/with "quote"`,
		`{"cwd":"/a\\b"}`:                        `/a\b`,
		`{"cwd":null,"y":{"cwd":"/second"}}`:     "/second",
		`{"mycwd":"/no"}`:                        "",
		`{"text":"the \"cwd\" is","cwd":"/yes"}`: "/yes",
		`{"cwd":"/cut off`:                       "",
		``:                                       "",
		`{"cwd":""}`:                             "",
	} {
		if got := jsonStringIn([]byte(in), "cwd"); got != want {
			t.Errorf("jsonStringIn(%s) = %q, want %q", in, got, want)
		}
	}
}
