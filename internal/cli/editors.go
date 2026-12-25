package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// editorNames are the editors that `salvo code` knows, in the order it tries them.
var editorNames = []string{"cursor", "code", "windsurf", "zed"}

var editorTitles = map[string]string{
	"cursor":   "Cursor",
	"code":     "VS Code",
	"windsurf": "Windsurf",
	"zed":      "Zed",
}

// editorBundles are the command line programs inside the Mac apps, for a user
// who never put the editor's command on the PATH.
var editorBundles = map[string][]string{
	"cursor":   {"Cursor.app/Contents/Resources/app/bin/cursor"},
	"code":     {"Visual Studio Code.app/Contents/Resources/app/bin/code"},
	"windsurf": {"Windsurf.app/Contents/Resources/app/bin/windsurf"},
	"zed":      {"Zed.app/Contents/MacOS/cli"},
}

func editorTitle(name string) string {
	if t, ok := editorTitles[name]; ok {
		return t
	}
	return name
}

// findEditor gives the program that opens the editor, or "". It looks on the
// PATH first, then inside the app in /Applications or ~/Applications.
func findEditor(name string) string {
	if bin, err := exec.LookPath(name); err == nil {
		return bin
	}
	if runtime.GOOS != "darwin" {
		return ""
	}
	home, _ := os.UserHomeDir()
	for _, inner := range editorBundles[name] {
		for _, folder := range []string{"/Applications", filepath.Join(home, "Applications")} {
			path := filepath.Join(folder, inner)
			if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return path
			}
		}
	}
	return ""
}
