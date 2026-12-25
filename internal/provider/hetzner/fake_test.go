package hetzner

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
)

// testToken is not a real token. The fake API accepts only this value.
const testToken = "unit-test-token"

// call is one request that the fake API got.
type call struct {
	Method string
	Path   string
	Query  string
	Body   string
}

func (c call) String() string { return c.Method + " " + c.Path }

// fakeAPI is a small Hetzner Cloud API in memory. It keeps servers, volumes,
// keys, firewalls and images, and it records every request.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	calls     []call
	nextID    int64
	servers   map[int64]*schema.Server
	volumes   map[int64]*schema.Volume
	keys      map[int64]*schema.SSHKey
	firewalls map[int64]*schema.Firewall
	images    map[int64]*schema.Image
	actions   map[int64]*schema.Action

	types []schema.ServerType

	// override answers a request before the normal handler, when it is set
	// for "METHOD /path".
	override map[string]func(w http.ResponseWriter, r *http.Request)
	// createActionError makes the create action of the next server fail.
	createActionError *schema.ActionError
	// ignoreShutdown makes a server stay on after a shutdown request.
	ignoreShutdown bool
}

func newFake(t *testing.T) (*fakeAPI, *Provider) {
	t.Helper()
	f := &fakeAPI{
		t:         t,
		nextID:    1000,
		servers:   map[int64]*schema.Server{},
		volumes:   map[int64]*schema.Volume{},
		keys:      map[int64]*schema.SSHKey{},
		firewalls: map[int64]*schema.Firewall{},
		images:    map[int64]*schema.Image{},
		actions:   map[int64]*schema.Action{},
		override:  map[string]func(http.ResponseWriter, *http.Request){},
		types:     testTypes(),
	}
	f.images[100] = &schema.Image{ID: 100, Type: "system", Status: "available", Name: hcloud.Ptr("ubuntu-24.04"), Description: "Ubuntu 24.04", Architecture: "x86"}
	f.images[101] = &schema.Image{ID: 101, Type: "system", Status: "available", Name: hcloud.Ptr("ubuntu-24.04"), Description: "Ubuntu 24.04", Architecture: "arm"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)

	p, err := newProvider(testToken,
		hcloud.WithEndpoint(f.srv.URL),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: hcloud.ConstantBackoff(time.Millisecond)}),
		hcloud.WithRetryOpts(hcloud.RetryOpts{BackoffFunc: hcloud.ConstantBackoff(time.Millisecond), MaxRetries: 1}),
	)
	if err != nil {
		t.Fatal(err)
	}
	p.pollEvery = time.Millisecond
	p.shutdownGrace = 20 * time.Millisecond
	return f, p
}

func testTypes() []schema.ServerType {
	price := func(loc, net string) schema.PricingServerTypePrice {
		return schema.PricingServerTypePrice{Location: loc, PriceHourly: schema.Price{Net: net, Gross: "9"}}
	}
	loc := func(name string, available, deprecated bool) schema.ServerTypeLocation {
		l := schema.ServerTypeLocation{Name: name, Available: available}
		if deprecated {
			l.Deprecation = &schema.DeprecationInfo{Announced: time.Now(), UnavailableAfter: time.Now()}
		}
		return l
	}
	return []schema.ServerType{
		{ID: 1, Name: "cpx22", Cores: 2, Memory: 4, Disk: 80, CPUType: "shared", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("fsn1", "0.0200000000"), price("hel1", "0.0264000000")},
			Locations: []schema.ServerTypeLocation{loc("fsn1", true, false), loc("hel1", true, false)}},
		{ID: 2, Name: "cx23", Cores: 2, Memory: 4, Disk: 40, CPUType: "shared", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("hel1", "0.0088000000")},
			Locations: []schema.ServerTypeLocation{loc("hel1", false, false)}},
		{ID: 3, Name: "cax11", Cores: 2, Memory: 4, Disk: 40, CPUType: "shared", Architecture: "arm",
			Prices:    []schema.PricingServerTypePrice{price("hel1", "0.0096000000")},
			Locations: []schema.ServerTypeLocation{loc("hel1", true, false)}},
		{ID: 4, Name: "ccx13", Cores: 2, Memory: 8, Disk: 80, CPUType: "dedicated", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("hel1", "0.0585000000")},
			Locations: []schema.ServerTypeLocation{loc("hel1", true, false)}},
		// Deprecated in hel1: not an offer there.
		{ID: 5, Name: "cpx11", Cores: 2, Memory: 2, Disk: 40, CPUType: "shared", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("hel1", "0.0088000000"), price("fsn1", "0.0070000000")},
			Locations: []schema.ServerTypeLocation{loc("hel1", false, true), loc("fsn1", true, false)}},
		// Not sold in hel1 at all.
		{ID: 6, Name: "cpx32", Cores: 4, Memory: 8, Disk: 160, CPUType: "shared", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("fsn1", "0.0400000000")},
			Locations: []schema.ServerTypeLocation{loc("fsn1", true, false)}},
		// Listed as available, but without a price for hel1.
		{ID: 7, Name: "cpx42", Cores: 8, Memory: 16, Disk: 320, CPUType: "shared", Architecture: "x86",
			Prices:    []schema.PricingServerTypePrice{price("fsn1", "0.0900000000")},
			Locations: []schema.ServerTypeLocation{loc("hel1", true, false)}},
	}
}

func (f *fakeAPI) id() int64 {
	f.nextID++
	return f.nextID
}

// action stores a finished action and returns it.
func (f *fakeAPI) action(command string) schema.Action {
	a := schema.Action{ID: f.id(), Status: "success", Command: command, Progress: 100, Started: time.Now()}
	f.actions[a.ID] = &a
	return a
}

// recorded returns the requests that match "METHOD /path-prefix".
func (f *fakeAPI) recorded(method, prefix string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if (method == "" || c.Method == method) && strings.HasPrefix(c.Path, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// writes returns every request that changes something, in order.
func (f *fakeAPI) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Method != http.MethodGet {
			out = append(out, c.String())
		}
	}
	return out
}

func (f *fakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func failWith(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(schema.ErrorResponse{Error: schema.Error{Code: code, Message: message}})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func matches(labels map[string]string, selector string) bool {
	if selector == "" {
		return true
	}
	for _, part := range strings.Split(selector, ",") {
		k, v, _ := strings.Cut(part, "=")
		if labels[k] != v {
			return false
		}
	}
	return true
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(body)})

	if r.Header.Get("Authorization") != "Bearer "+testToken {
		failWith(w, http.StatusUnauthorized, "unauthorized", "unable to authenticate")
		return
	}
	if h := f.override[r.Method+" "+r.URL.Path]; h != nil {
		h(w, r)
		return
	}

	q := r.URL.Query()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var id int64
	if len(parts) > 1 {
		id, _ = strconv.ParseInt(parts[1], 10, 64)
	}
	notFound := func() { failWith(w, http.StatusNotFound, "not_found", parts[0]+" not found") }

	switch parts[0] {
	case "locations":
		reply(w, 200, schema.LocationListResponse{Locations: []schema.Location{
			{ID: 4, Name: "ash", City: "Ashburn, VA", Country: "US", NetworkZone: "us-east"},
			{ID: 1, Name: "fsn1", City: "Falkenstein", Country: "DE", NetworkZone: "eu-central"},
			{ID: 3, Name: "hel1", City: "Helsinki", Country: "FI", NetworkZone: "eu-central"},
			{ID: 6, Name: "sin", City: "Singapore", Country: "SG", NetworkZone: "ap-southeast"},
		}})

	case "server_types":
		var out []schema.ServerType
		for _, st := range f.types {
			if n := q.Get("name"); n == "" || n == st.Name {
				out = append(out, st)
			}
		}
		reply(w, 200, schema.ServerTypeListResponse{ServerTypes: out})

	case "pricing":
		reply(w, 200, schema.PricingGetResponse{Pricing: schema.Pricing{
			Currency: "EUR",
			Volume:   schema.PricingVolume{PricePerGBPerMonth: schema.Price{Net: "0.0440000000", Gross: "0.0523600000"}},
		}})

	case "actions":
		var out []schema.Action
		for _, s := range q["id"] {
			n, _ := strconv.ParseInt(s, 10, 64)
			if a := f.actions[n]; a != nil {
				out = append(out, *a)
			}
		}
		reply(w, 200, schema.ActionListResponse{Actions: out})

	case "ssh_keys":
		switch r.Method {
		case http.MethodGet:
			var out []schema.SSHKey
			for _, k := range f.keys {
				if fp := q.Get("fingerprint"); fp != "" && fp != k.Fingerprint {
					continue
				}
				out = append(out, *k)
			}
			reply(w, 200, schema.SSHKeyListResponse{SSHKeys: out})
		case http.MethodPost:
			var req schema.SSHKeyCreateRequest
			_ = json.Unmarshal(body, &req)
			for _, k := range f.keys {
				if k.Name == req.Name || strings.Fields(k.PublicKey)[1] == strings.Fields(req.PublicKey)[1] {
					failWith(w, http.StatusConflict, "uniqueness_error", "SSH key not unique")
					return
				}
			}
			k := &schema.SSHKey{ID: f.id(), Name: req.Name, PublicKey: req.PublicKey, Fingerprint: fingerprintOf(f.t, req.PublicKey), Created: time.Now()}
			if req.Labels != nil {
				k.Labels = *req.Labels
			}
			f.keys[k.ID] = k
			reply(w, 201, schema.SSHKeyCreateResponse{SSHKey: *k})
		default:
			f.t.Errorf("the provider must not change or delete an SSH key: %s %s", r.Method, r.URL.Path)
			notFound()
		}

	case "firewalls":
		switch {
		case r.Method == http.MethodGet:
			var out []schema.Firewall
			for _, fw := range f.firewalls {
				if n := q.Get("name"); n == "" || n == fw.Name {
					out = append(out, *fw)
				}
			}
			reply(w, 200, schema.FirewallListResponse{Firewalls: out})
		case r.Method == http.MethodPost && len(parts) == 1:
			var req schema.FirewallCreateRequest
			_ = json.Unmarshal(body, &req)
			fw := &schema.Firewall{ID: f.id(), Name: req.Name, Created: time.Now()}
			if req.Labels != nil {
				fw.Labels = *req.Labels
			}
			for _, rule := range req.Rules {
				fw.Rules = append(fw.Rules, schema.FirewallRule(rule))
			}
			f.firewalls[fw.ID] = fw
			reply(w, 201, schema.FirewallCreateResponse{Firewall: *fw})
		case r.Method == http.MethodPost && len(parts) == 4 && parts[3] == "set_rules":
			fw := f.firewalls[id]
			if fw == nil {
				notFound()
				return
			}
			var req schema.FirewallActionSetRulesRequest
			_ = json.Unmarshal(body, &req)
			fw.Rules = nil
			for _, rule := range req.Rules {
				fw.Rules = append(fw.Rules, schema.FirewallRule(rule))
			}
			reply(w, 201, schema.FirewallActionSetRulesResponse{Actions: []schema.Action{f.action("set_firewall_rules")}})
		default:
			f.t.Errorf("unexpected firewall request: %s %s", r.Method, r.URL.Path)
			notFound()
		}

	case "images":
		switch {
		case r.Method == http.MethodGet && len(parts) == 1:
			var out []schema.Image
			for _, img := range f.images {
				if n := q.Get("name"); n != "" && (img.Name == nil || *img.Name != n) {
					continue
				}
				if a := q.Get("architecture"); a != "" && a != img.Architecture {
					continue
				}
				if ty := q.Get("type"); ty != "" && ty != img.Type {
					continue
				}
				if st := q.Get("status"); st != "" && st != img.Status {
					continue
				}
				if !matches(img.Labels, q.Get("label_selector")) {
					continue
				}
				out = append(out, *img)
			}
			reply(w, 200, schema.ImageListResponse{Images: out})
		case r.Method == http.MethodGet:
			if img := f.images[id]; img != nil {
				reply(w, 200, schema.ImageGetResponse{Image: *img})
				return
			}
			notFound()
		case r.Method == http.MethodDelete:
			if f.images[id] == nil {
				notFound()
				return
			}
			delete(f.images, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound()
		}

	case "volumes":
		f.serveVolumes(w, r, parts, id, body)

	case "servers":
		f.serveServers(w, r, parts, id, body)

	default:
		f.t.Errorf("the fake API does not know %s %s", r.Method, r.URL.Path)
		notFound()
	}
}

func (f *fakeAPI) serveVolumes(w http.ResponseWriter, r *http.Request, parts []string, id int64, body []byte) {
	q := r.URL.Query()
	notFound := func() { failWith(w, http.StatusNotFound, "not_found", "volume not found") }
	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		var out []schema.Volume
		for _, v := range f.volumes {
			if n := q.Get("name"); n != "" && n != v.Name {
				continue
			}
			if !matches(v.Labels, q.Get("label_selector")) {
				continue
			}
			out = append(out, *v)
		}
		reply(w, 200, schema.VolumeListResponse{Volumes: out})
	case r.Method == http.MethodGet:
		if v := f.volumes[id]; v != nil {
			reply(w, 200, schema.VolumeGetResponse{Volume: *v})
			return
		}
		notFound()
	case r.Method == http.MethodPost && len(parts) == 1:
		var req schema.VolumeCreateRequest
		_ = json.Unmarshal(body, &req)
		for _, v := range f.volumes {
			if v.Name == req.Name {
				failWith(w, http.StatusConflict, "uniqueness_error", "volume name is already used")
				return
			}
		}
		v := &schema.Volume{ID: f.id(), Name: req.Name, Size: req.Size, Status: "available", Format: req.Format, Created: time.Now()}
		if req.Location != nil {
			v.Location = schema.Location{Name: req.Location.Name}
		}
		if req.Labels != nil {
			v.Labels = *req.Labels
		}
		v.LinuxDevice = "/dev/disk/by-id/scsi-0HC_Volume_" + strconv.FormatInt(v.ID, 10)
		f.volumes[v.ID] = v
		a := f.action("create_volume")
		reply(w, 201, schema.VolumeCreateResponse{Volume: *v, Action: &a})
	case r.Method == http.MethodDelete:
		v := f.volumes[id]
		switch {
		case v == nil:
			notFound()
		case v.Protection.Delete:
			failWith(w, http.StatusUnprocessableEntity, "protected", "volume deletion is protected")
		case v.Server != nil:
			failWith(w, http.StatusUnprocessableEntity, "invalid_input", "volume is attached to a server")
		default:
			delete(f.volumes, id)
			w.WriteHeader(http.StatusNoContent)
		}
	case r.Method == http.MethodPost && len(parts) == 4:
		v := f.volumes[id]
		if v == nil {
			notFound()
			return
		}
		switch parts[3] {
		case "detach":
			if v.Server != nil {
				if s := f.servers[*v.Server]; s != nil {
					s.Volumes = nil
				}
			}
			v.Server = nil
			reply(w, 201, schema.VolumeActionDetachVolumeResponse{Action: f.action("detach_volume")})
		case "change_protection":
			var req schema.VolumeActionChangeProtectionRequest
			_ = json.Unmarshal(body, &req)
			if req.Delete != nil {
				v.Protection.Delete = *req.Delete
			}
			reply(w, 201, schema.VolumeActionChangeProtectionResponse{Action: f.action("change_protection")})
		case "resize":
			var req schema.VolumeActionResizeVolumeRequest
			_ = json.Unmarshal(body, &req)
			v.Size = req.Size
			reply(w, 201, schema.VolumeActionResizeVolumeResponse{Action: f.action("resize_volume")})
		default:
			f.t.Errorf("unexpected volume action: %s", r.URL.Path)
			notFound()
		}
	default:
		notFound()
	}
}

func (f *fakeAPI) serveServers(w http.ResponseWriter, r *http.Request, parts []string, id int64, body []byte) {
	q := r.URL.Query()
	notFound := func() { failWith(w, http.StatusNotFound, "not_found", "server not found") }
	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		var out []schema.Server
		for _, s := range f.servers {
			if n := q.Get("name"); n != "" && n != s.Name {
				continue
			}
			if !matches(s.Labels, q.Get("label_selector")) {
				continue
			}
			out = append(out, *s)
		}
		reply(w, 200, schema.ServerListResponse{Servers: out})
	case r.Method == http.MethodGet:
		if s := f.servers[id]; s != nil {
			reply(w, 200, schema.ServerGetResponse{Server: *s})
			return
		}
		notFound()
	case r.Method == http.MethodPost && len(parts) == 1:
		var req schema.ServerCreateRequest
		_ = json.Unmarshal(body, &req)
		for _, s := range f.servers {
			if s.Name == req.Name {
				failWith(w, http.StatusConflict, "uniqueness_error", "server name is already used")
				return
			}
		}
		s := &schema.Server{ID: f.id(), Name: req.Name, Status: "running", Created: time.Now(), Volumes: req.Volumes,
			Location: schema.Location{Name: req.Location}}
		s.PublicNet.IPv4.IP = "203.0.113.10"
		for _, st := range f.types {
			if st.Name == req.ServerType.Name {
				s.ServerType = st
			}
		}
		if req.Labels != nil {
			s.Labels = *req.Labels
		}
		for _, vid := range req.Volumes {
			if v := f.volumes[vid]; v != nil {
				v.Server = hcloud.Ptr(s.ID)
			}
		}
		f.servers[s.ID] = s
		a := f.action("create_server")
		if f.createActionError != nil {
			// The call works, and the action fails later.
			stored := f.actions[a.ID]
			stored.Status, stored.Error = "error", f.createActionError
			a.Status = "running"
			f.createActionError = nil
		}
		reply(w, 201, schema.ServerCreateResponse{Server: *s, Action: a, NextActions: []schema.Action{f.action("start_server")}})
	case r.Method == http.MethodDelete:
		s := f.servers[id]
		if s == nil {
			notFound()
			return
		}
		for _, vid := range s.Volumes {
			if v := f.volumes[vid]; v != nil {
				v.Server = nil
			}
		}
		delete(f.servers, id)
		reply(w, 200, schema.ServerDeleteResponse{Action: f.action("delete_server")})
	case r.Method == http.MethodPost && len(parts) == 4:
		s := f.servers[id]
		if s == nil {
			notFound()
			return
		}
		switch parts[3] {
		case "shutdown":
			if !f.ignoreShutdown {
				s.Status = "off"
			}
			reply(w, 201, schema.ServerActionShutdownResponse{Action: f.action("shutdown_server")})
		case "poweroff":
			s.Status = "off"
			reply(w, 201, schema.ServerActionPoweroffResponse{Action: f.action("stop_server")})
		case "create_image":
			var req schema.ServerActionCreateImageRequest
			_ = json.Unmarshal(body, &req)
			img := &schema.Image{ID: f.id(), Type: "snapshot", Status: "available", Architecture: s.ServerType.Architecture,
				ImageSize: hcloud.Ptr(float32(1.5)), Created: hcloud.Ptr(time.Now())}
			if req.Description != nil {
				img.Description = *req.Description
			}
			if req.Labels != nil {
				img.Labels = *req.Labels
			}
			f.images[img.ID] = img
			reply(w, 201, schema.ServerActionCreateImageResponse{Action: f.action("create_image"), Image: *img})
		default:
			f.t.Errorf("unexpected server action: %s", r.URL.Path)
			notFound()
		}
	default:
		notFound()
	}
}
