package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFindEditorOnPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "windsurf")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", t.TempDir())
	if got := findEditor("windsurf"); got != bin {
		t.Fatalf("findEditor(windsurf) = %q, want %q", got, bin)
	}
	if got := findEditor("no-such-editor"); got != "" {
		t.Fatalf("findEditor(no-such-editor) = %q, want empty", got)
	}
}

func TestFindEditorInHomeApplications(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Mac apps only")
	}
	if _, err := os.Stat("/Applications/Visual Studio Code.app"); err == nil {
		t.Skip("VS Code is in /Applications; the home folder would not be looked at")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	bin := filepath.Join(home, "Applications", "Visual Studio Code.app", "Contents", "Resources", "app", "bin", "code")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findEditor("code"); got != bin {
		t.Fatalf("findEditor(code) = %q, want %q", got, bin)
	}
}
