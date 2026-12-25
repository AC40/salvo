package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// Cloud names, as in provider.Kind.
const (
	cloudHetzner = "hetzner"
	cloudAzure   = "azure"
	cloudGCP     = "gcp"
)

const metadataIP = "http://169.254.169.254"

// userDataRequest says where a cloud keeps the machine config.
type userDataRequest struct {
	URLs   []string
	Header [2]string
}

func userDataRequestFor(cloud string) (userDataRequest, bool) {
	switch cloud {
	case cloudHetzner:
		return userDataRequest{URLs: []string{metadataIP + "/hetzner/v1/userdata"}}, true
	case cloudAzure:
		return userDataRequest{
			URLs:   []string{metadataIP + "/metadata/instance/compute/userData?api-version=2021-01-01&format=text"},
			Header: [2]string{"Metadata", "true"},
		}, true
	case cloudGCP:
		return userDataRequest{
			// The name needs DNS, which can come up a moment later than
			// the address.
			URLs: []string{
				"http://metadata.google.internal/computeMetadata/v1/instance/attributes/salvo-config",
				metadataIP + "/computeMetadata/v1/instance/attributes/salvo-config",
			},
			Header: [2]string{"Metadata-Flavor", "Google"},
		}, true
	}
	return userDataRequest{}, false
}

// cloudFromVendor maps the DMI vendor string of a server to a cloud.
func cloudFromVendor(vendor string) string {
	v := strings.ToLower(strings.TrimSpace(vendor))
	switch {
	case strings.Contains(v, "hetzner"):
		return cloudHetzner
	case strings.Contains(v, "microsoft"):
		return cloudAzure
	case strings.Contains(v, "google"):
		return cloudGCP
	}
	return ""
}

// detectCloud reads the vendor that the firmware reports.
func (e *Env) detectCloud() string {
	for _, f := range []string{"/sys/class/dmi/id/sys_vendor", "/sys/class/dmi/id/board_vendor", "/sys/class/dmi/id/bios_vendor", "/sys/class/dmi/id/product_name"} {
		if c := cloudFromVendor(e.readTrim(f)); c != "" {
			return c
		}
	}
	return ""
}

// httpGet fetches a URL from the metadata service.
func (e *Env) httpGet(url string, header [2]string) ([]byte, int, error) {
	// The metadata service is one hop away. Early in the boot a packet can
	// get lost, and a new try is better than a long wait.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if header[0] != "" {
		req.Header.Set(header[0], header[1])
	}
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return body, resp.StatusCode, err
}

// machineLine starts the line of a boot script that holds the machine config.
const machineLine = "# salvo-machine: "

// parseMachine reads the machine config from user data. Azure hands the
// document over base64 encoded, so a text that is not JSON is decoded first.
func parseMachine(data []byte) (*agentapi.Machine, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, errors.New("the user data is empty")
	}
	// A server that starts from the cloud's own image gets a boot script, with
	// the config in a comment line of it (hetzner.StockUserData).
	if _, rest, ok := bytes.Cut(data, []byte("\n"+machineLine)); ok {
		data, _, _ = bytes.Cut(rest, []byte("\n"))
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			return nil, errors.New("the machine config in the user data is empty")
		}
	}
	if data[0] != '{' {
		dec, err := base64.StdEncoding.DecodeString(string(data))
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(string(data), "="))
		}
		if err != nil {
			return nil, errors.New("the user data is neither JSON nor base64")
		}
		data = bytes.TrimSpace(dec)
	}
	var m agentapi.Machine
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("the user data is not a machine config: %v", err)
	}
	if m.Name == "" {
		return nil, errors.New("the user data has no machine name")
	}
	if m.Role == "" {
		m.Role = "server"
	}
	if m.User == "" {
		m.User = "salvo"
	}
	if !validUserName(m.User) {
		return nil, fmt.Errorf("the user name %q is not a legal Linux account name", m.User)
	}
	if !validHostName(m.Name) {
		return nil, fmt.Errorf("the machine name %q is not a legal host name", m.Name)
	}
	keys := m.AuthorizedKeys[:0]
	for _, k := range m.AuthorizedKeys {
		k = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ").Replace(k))
		if k != "" && !strings.HasPrefix(k, "#") {
			keys = append(keys, k)
		}
	}
	m.AuthorizedKeys = keys
	return &m, nil
}

var (
	userNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	hostNameRE = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

func validUserName(s string) bool { return userNameRE.MatchString(s) && s != "root" }
func validHostName(s string) bool { return hostNameRE.MatchString(s) }

// fetchMachine asks the metadata service for the machine config. It tries
// for about a minute, because the network can still be coming up.
func (e *Env) fetchMachine() (*agentapi.Machine, error) {
	clouds := []string{cloudHetzner, cloudAzure, cloudGCP}
	if c := e.detectCloud(); c != "" {
		clouds = []string{c}
	}
	var last error
	deadline := e.Now().Add(60 * time.Second)
	answers := 0
	for {
		answered := false
		for _, cloud := range clouds {
			req, _ := userDataRequestFor(cloud)
			for _, url := range req.URLs {
				body, status, err := e.httpGet(url, req.Header)
				if err != nil {
					last = fmt.Errorf("the metadata service of %s did not answer: %v", cloud, err)
					continue
				}
				answered = true
				if status != http.StatusOK {
					last = fmt.Errorf("the metadata service of %s has no user data (status %d)", cloud, status)
					continue
				}
				m, perr := parseMachine(body)
				if perr != nil {
					last = perr
					continue
				}
				if m.Provider == "" {
					m.Provider = cloud
				}
				return m, nil
			}
		}
		// An answer that is not a machine config stays wrong, so three
		// tries are enough. No answer at all can be a slow network.
		if answered {
			answers++
		}
		if answers >= 3 || !e.Now().Before(deadline) {
			break
		}
		if answered {
			e.Sleep(2 * time.Second)
		} else {
			// The network is not up yet. Everybody waits for this step.
			e.Sleep(150 * time.Millisecond)
		}
	}
	if last == nil {
		last = errors.New("no metadata service answered")
	}
	return nil, last
}

// loadMachine reads the machine config that prepare wrote.
func (e *Env) loadMachine() (*agentapi.Machine, error) {
	var m agentapi.Machine
	if err := e.readJSON(agentapi.MachineFile, &m); err != nil {
		return nil, err
	}
	if m.User == "" {
		m.User = "salvo"
	}
	if m.Role == "" {
		m.Role = "server"
	}
	return &m, nil
}

// userHome is the home folder of the machine's account on a Salvo server.
func userHome(user string) string { return homeDir + "/" + user }

// homeOf is the home folder of the machine's account. A server that Salvo
// did not make can keep it anywhere.
func homeOf(m *agentapi.Machine) string {
	if m.Home != "" {
		return m.Home
	}
	return userHome(m.User)
}
