package cli

import "testing"

func TestFolderOnMachine(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "/home/robin",
		"~":                     "/home/robin",
		"~/dev/app":             "/home/robin/dev/app",
		"dev/app":               "/home/robin/dev/app",
		"/srv/app":              "/srv/app",
		"/Users/robby":          "/home/robin",
		"/Users/robby/dev/app":  "/home/robin/dev/app",
		"/Users/robbyx/dev/app": "/Users/robbyx/dev/app",
	} {
		if got := folderOnMachine(in, "robin", "/Users/robby"); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
