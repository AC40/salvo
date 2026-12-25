package agent

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/agentapi"
)

const machineJSON = `{
  "name": "ci",
  "provider": "",
  "location": "hel1",
  "user": "robin",
  "authorized_keys": ["ssh-ed25519 AAAAC3Nza one@mac", "  ", "ssh-ed25519 AAAAC3Nzb two@mac\n"],
  "volume_devices": ["/dev/disk/by-id/scsi-0HC_Volume_123"],
  "role": "server",
  "idle": {"minutes": 45, "max_hours": 12},
  "tools": ["claude", "tailscale"]
}`

func TestParseMachine(t *testing.T) {
	m, err := parseMachine([]byte(machineJSON))
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "ci" || m.User != "robin" || m.Idle.Minutes != 45 || m.Idle.MaxHours != 12 || m.Role != "server" {
		t.Errorf("machine = %+v", m)
	}
	if len(m.AuthorizedKeys) != 2 || m.AuthorizedKeys[1] != "ssh-ed25519 AAAAC3Nzb two@mac" {
		t.Errorf("keys = %q", m.AuthorizedKeys)
	}

	// Azure hands the same document over base64 encoded.
	enc := base64.StdEncoding.EncodeToString([]byte(machineJSON))
	m2, err := parseMachine([]byte(enc + "\n"))
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	if m2.Name != "ci" || m2.VolumeDevices[0] != "/dev/disk/by-id/scsi-0HC_Volume_123" {
		t.Errorf("base64 machine = %+v", m2)
	}
	// Without padding.
	if _, err := parseMachine([]byte(strings.TrimRight(enc, "="))); err != nil {
		t.Errorf("base64 without padding: %v", err)
	}

	// Defaults.
	m3, err := parseMachine([]byte(`{"name":"x1"}`))
	if err != nil || m3.User != "salvo" || m3.Role != "server" {
		t.Errorf("defaults = %+v, %v", m3, err)
	}

	for name, bad := range map[string]string{
		"empty":            "",
		"cloud-config":     "#cloud-config\nusers: []\n",
		"no name":          `{"user":"robin"}`,
		"root as user":     `{"name":"ci","user":"root"}`,
		"user with a dot":  `{"name":"ci","user":"a.b"}`,
		"shell in a name":  `{"name":"ci; rm -rf /","user":"robin"}`,
		"user starts with": `{"name":"ci","user":"-robin"}`,
	} {
		if _, err := parseMachine([]byte(bad)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCloudFromVendor(t *testing.T) {
	for vendor, want := range map[string]string{
		"Hetzner\n":             "hetzner",
		"Microsoft Corporation": "azure",
		"Google":                "gcp",
		"Google Compute Engine": "gcp",
		"QEMU":                  "",
		"":                      "",
	} {
		if got := cloudFromVendor(vendor); got != want {
			t.Errorf("cloudFromVendor(%q) = %q, want %q", vendor, got, want)
		}
	}
}

func TestFetchMachine(t *testing.T) {
	t.Run("hetzner", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
		te.web.text("GET http://169.254.169.254/hetzner/v1/userdata", 200, machineJSON)
		m, err := te.fetchMachine()
		if err != nil {
			t.Fatal(err)
		}
		if m.Name != "ci" || m.Provider != "hetzner" {
			t.Errorf("machine = %+v", m)
		}
	})
	t.Run("azure sends base64 and needs the header", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Microsoft Corporation\n")
		te.web.route("GET http://169.254.169.254/metadata/instance/compute/userData?api-version=2021-01-01&format=text", func(r *http.Request) (int, string) {
			if r.Header.Get("Metadata") != "true" {
				return 400, "Required metadata header not specified"
			}
			return 200, base64.StdEncoding.EncodeToString([]byte(machineJSON))
		})
		m, err := te.fetchMachine()
		if err != nil {
			t.Fatal(err)
		}
		if m.Name != "ci" || m.Provider != "azure" || m.User != "robin" {
			t.Errorf("machine = %+v", m)
		}
	})
	t.Run("gcp needs the header and falls back to the address", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Google\n")
		// The name does not resolve yet; the address answers.
		te.web.route("GET http://169.254.169.254/computeMetadata/v1/instance/attributes/salvo-config", func(r *http.Request) (int, string) {
			if r.Header.Get("Metadata-Flavor") != "Google" {
				return 403, "Missing Metadata-Flavor:Google header."
			}
			return 200, machineJSON
		})
		m, err := te.fetchMachine()
		if err != nil {
			t.Fatal(err)
		}
		if m.Name != "ci" || m.Provider != "gcp" {
			t.Errorf("machine = %+v", m)
		}
	})
	t.Run("the config in a boot script", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
		te.web.text("GET http://169.254.169.254/hetzner/v1/userdata", 200,
			"Content-Type: multipart/mixed\n\n#!/bin/sh\n# salvo-machine: "+strings.ReplaceAll(machineJSON, "\n", " ")+"\necho hello\n")
		m, err := te.fetchMachine()
		if err != nil || m.Name != "ci" {
			t.Errorf("machine = %+v, %v", m, err)
		}
	})
	t.Run("retries while the network comes up", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
		calls := 0
		te.web.route("GET http://169.254.169.254/hetzner/v1/userdata", func(*http.Request) (int, string) {
			calls++
			if calls < 4 {
				return 503, "starting"
			}
			return 200, machineJSON
		})
		// Status 503 counts as an answer, so three of them end the wait.
		if _, err := te.fetchMachine(); err == nil {
			t.Error("want an error after three wrong answers")
		}
		te2 := newTestEnv(t)
		te2.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
		start := te2.clock.Now()
		// No route at all: the network is down. After a while it comes up.
		go func() {}()
		tries := 0
		te2.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			tries++
			if tries < 10 {
				return nil, &fakeNetError{"network is unreachable"}
			}
			return te2.web.RoundTrip(r)
		})
		te2.web.text("GET http://169.254.169.254/hetzner/v1/userdata", 200, machineJSON)
		m, err := te2.fetchMachine()
		if err != nil || m.Name != "ci" {
			t.Fatalf("machine = %+v, %v", m, err)
		}
		if waited := te2.clock.Now().Sub(start); waited < 1e9 || waited > 5e9 {
			// Everybody waits for this step of the boot, so the tries are close together.
			t.Errorf("waited %v in 9 tries", waited)
		}
	})
	t.Run("gives up when nothing answers", func(t *testing.T) {
		te := newTestEnv(t)
		te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
		start := te.clock.Now()
		if _, err := te.fetchMachine(); err == nil {
			t.Error("want an error")
		}
		if waited := te.clock.Now().Sub(start); waited < 60e9 || waited > 70e9 {
			t.Errorf("waited %v, want about a minute", waited)
		}
	})
	t.Run("unknown cloud tries all three", func(t *testing.T) {
		te := newTestEnv(t)
		te.web.text("GET http://169.254.169.254/hetzner/v1/userdata", 404, "")
		te.web.text("GET http://169.254.169.254/metadata/instance/compute/userData?api-version=2021-01-01&format=text", 200,
			base64.StdEncoding.EncodeToString([]byte(machineJSON)))
		m, err := te.fetchMachine()
		if err != nil || m.Provider != "azure" {
			t.Errorf("machine = %+v, %v", m, err)
		}
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMergeAuthorizedKeys(t *testing.T) {
	keys := []string{"ssh-ed25519 AAAA1 salvo@mac", "ssh-ed25519 AAAA2 phone"}
	block := keysBegin + "\nssh-ed25519 AAAA1 salvo@mac\nssh-ed25519 AAAA2 phone\n" + keysEnd + "\n"

	if got := mergeAuthorizedKeys("", keys); got != block {
		t.Errorf("empty file:\n%s", got)
	}
	// Lines that the user added by hand stay, in their order.
	mine := "ssh-rsa AAAAB3 my-laptop\n# a note\nssh-ed25519 AAAA9 ci\n"
	got := mergeAuthorizedKeys(mine, keys)
	if got != block+mine {
		t.Errorf("with own lines:\n%s", got)
	}
	// The block comes first, so that its lines win over a line of
	// cloud-init for the same key that only prints a message.
	if !strings.HasPrefix(got, keysBegin) {
		t.Error("the block is not first")
	}
	// A second run changes nothing.
	if again := mergeAuthorizedKeys(got, keys); again != got {
		t.Errorf("not stable:\n%s", again)
	}
	// New keys replace the old block and nothing else.
	got2 := mergeAuthorizedKeys(got, []string{"ssh-ed25519 AAAA3 new"})
	want2 := keysBegin + "\nssh-ed25519 AAAA3 new\n" + keysEnd + "\n" + mine
	if got2 != want2 {
		t.Errorf("new keys:\n%s", got2)
	}
	// Own lines before and after an old block stay.
	mixed := "ssh-rsa BEFORE x\n" + block + "ssh-rsa AFTER y\n"
	got3 := mergeAuthorizedKeys(mixed, keys)
	if got3 != block+"ssh-rsa BEFORE x\nssh-rsa AFTER y\n" {
		t.Errorf("mixed:\n%s", got3)
	}
	// Doubles and empty keys are dropped; a key with a line break cannot
	// smuggle in a second line.
	got4 := mergeAuthorizedKeys("", []string{"k1", "k1", "", "k2\ncommand=\"x\" k3"})
	if got4 != keysBegin+"\nk1\n"+keysEnd+"\n" {
		t.Errorf("doubles:\n%s", got4)
	}
	// Windows line ends and a missing last line break.
	got5 := mergeAuthorizedKeys("ssh-rsa A a\r\nssh-rsa B b", keys)
	if got5 != block+"ssh-rsa A a\nssh-rsa B b\n" {
		t.Errorf("line ends:\n%q", got5)
	}
	// No keys: the block is empty, own lines stay.
	if got6 := mergeAuthorizedKeys(mine, nil); got6 != keysBegin+"\n"+keysEnd+"\n"+mine {
		t.Errorf("no keys:\n%s", got6)
	}
}

func TestInstallKeys(t *testing.T) {
	te := newTestEnv(t)
	te.write("/home/robin/.ssh/authorized_keys", "ssh-rsa MINE laptop\n")
	if err := te.installKeys("/home/robin", 1000, 1000, []string{"ssh-ed25519 K salvo"}); err != nil {
		t.Fatal(err)
	}
	got := te.read("/home/robin/.ssh/authorized_keys")
	if !strings.Contains(got, "ssh-ed25519 K salvo\n") || !strings.HasSuffix(got, "ssh-rsa MINE laptop\n") {
		t.Errorf("file:\n%s", got)
	}
	if te.chowns["/home/robin/.ssh"] != [2]int{1000, 1000} || te.chowns["/home/robin/.ssh/authorized_keys"] != [2]int{1000, 1000} {
		t.Errorf("owners = %v", te.chowns)
	}
	_ = agentapi.Machine{}
}
