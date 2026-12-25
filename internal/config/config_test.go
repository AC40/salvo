package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/provider"
)

func TestNames(t *testing.T) {
	for _, ok := range []string{"a", "ci", "dev-2", "render1", strings.Repeat("a", 24)} {
		if err := ValidName(ok); err != nil {
			t.Errorf("%q must be valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Ci", "2fast", "-a", "a-", "a_b", "a b", strings.Repeat("a", 25)} {
		if err := ValidName(bad); err == nil {
			t.Errorf("%q must not be valid", bad)
		}
	}
	for _, bad := range []string{"root", "salvoadmin", "ubuntu", "Robin", "a b", ""} {
		if err := ValidUser(bad); err == nil {
			t.Errorf("the user %q must not be valid", bad)
		}
	}
	if err := ValidPackage("ffmpeg; rm -rf /"); err == nil {
		t.Error("a package name with a command in it was accepted")
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SALVO_CONFIG_DIR", dir)
	c, err := Load()
	if err != nil || !c.Empty() {
		t.Fatalf("a missing file must give an empty config: %+v %v", c, err)
	}
	c.Providers["hetzner"] = &Account{Kind: provider.Hetzner, Location: "hel1"}
	c.Machines["ci"] = &Machine{Provider: "hetzner", Size: "m", Tools: []string{"claude"}, AlwaysOn: true}
	c.Settings.TaxPercent = 19
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "config.toml"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("the config has mode %o", st.Mode().Perm())
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m := got.Machines["ci"]
	if m == nil || !m.AlwaysOn || m.Size != "m" || got.Settings.TaxPercent != 19 || got.Providers["hetzner"].Kind != provider.Hetzner {
		t.Errorf("after load: %+v", got)
	}
	m.Defaults()
	if m.VolumeGB != 40 || m.IdleMinutes != 30 || m.Arch != provider.ArchAMD64 || m.User == "" {
		t.Errorf("defaults: %+v", m)
	}
}

func TestResolveMachine(t *testing.T) {
	c := &Config{Machines: map[string]*Machine{}, Providers: map[string]*Account{}}
	var ue *UserError
	if _, err := c.ResolveMachine(""); !errors.As(err, &ue) || !strings.Contains(ue.Hint, "salvo new") {
		t.Errorf("no machines: %v", err)
	}
	c.Machines["ci"] = &Machine{}
	if n, err := c.ResolveMachine(""); err != nil || n != "ci" {
		t.Errorf("one machine is the default: %q %v", n, err)
	}
	c.Machines["big"] = &Machine{}
	if _, err := c.ResolveMachine(""); !errors.As(err, &ue) || !strings.Contains(ue.Message, "big, ci") {
		t.Errorf("two machines and no default: %v", err)
	}
	c.Settings.DefaultMachine = "big"
	if n, _ := c.ResolveMachine(""); n != "big" {
		t.Errorf("default: %q", n)
	}
	if _, err := c.ResolveMachine("nope"); !errors.As(err, &ue) {
		t.Errorf("unknown name: %v", err)
	}
}

func TestABrokenFileIsReported(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SALVO_CONFIG_DIR", dir)
	_ = os.WriteFile(filepath.Join(dir, "config.toml"), []byte("this is = = not toml"), 0o600)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "config.toml") {
		t.Errorf("want an error that names the file, got %v", err)
	}
}

func TestValidExistingUser(t *testing.T) {
	for _, ok := range []string{"robin.miller", "dev", "first.last-2", "root"} {
		if ValidExistingUser(ok) != nil {
			t.Errorf("%q must be allowed on an existing server", ok)
		}
	}
	for _, bad := range []string{"Robin", "a b", "", "x;rm"} {
		if ValidExistingUser(bad) == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
