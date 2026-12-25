package gcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
	cloudbilling "google.golang.org/api/cloudbilling/v1"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
)

// fakeCloud is a small Compute Engine and Cloud Billing Catalog API in
// memory. It keeps to the rules of the real API where the reference states
// them: names, labels, URL forms, required fields, which machine family
// takes which disk type, what is in use, and operations that are done later.
type fakeCloud struct {
	t       *testing.T
	srv     *httptest.Server
	project string

	mu        sync.Mutex
	zones     map[string]string // name -> UP or DOWN
	types     map[string][]*compute.MachineType
	networks  map[string]*compute.Network
	firewalls map[string]*compute.Firewall
	instances map[string]map[string]*compute.Instance
	disks     map[string]map[string]*compute.Disk
	images    map[string]*compute.Image
	ops       map[string]*fakeOp
	nextID    uint64
	nextIP    int

	// log holds "METHOD path" of every request.
	log []string
	// inserted holds the bodies of the instances.insert requests.
	inserted []*compute.Instance
	// filters holds the filter of every list request that had one.
	filters []string

	// Knobs.
	apiOff        bool // every Compute call answers 403 accessNotConfigured
	rejectFilter  bool // a list with a filter answers 400
	pageSize      int  // page size of lists, 0 = all on one page
	waitsToDone   int  // wait calls before an operation is DONE
	neverDone     bool // operations stay RUNNING
	subnetLag     int  // reads of a new network before its subnets show
	opError       func(kind, name string) *compute.OperationError
	httpError     func(method, path string) *fakeError
	billingStatus int // 0 = serve skus, else this HTTP status
	skus          []*cloudbilling.Sku
	skuCalls      int
}

type fakeOp struct {
	op    *compute.Operation
	waits int
}

type fakeError struct {
	status  int
	reason  string
	message string
}

const fakeProject = "test-project"

func newFake(t *testing.T) *fakeCloud {
	t.Helper()
	f := &fakeCloud{
		t:           t,
		project:     fakeProject,
		zones:       map[string]string{},
		types:       map[string][]*compute.MachineType{},
		networks:    map[string]*compute.Network{},
		firewalls:   map[string]*compute.Firewall{},
		instances:   map[string]map[string]*compute.Instance{},
		disks:       map[string]map[string]*compute.Disk{},
		images:      map[string]*compute.Image{},
		ops:         map[string]*fakeOp{},
		nextID:      1000,
		waitsToDone: 1,
	}
	for _, z := range []string{"europe-west4-a", "europe-west4-b", "us-central1-a", "asia-northeast1-b", "moon-base1-a"} {
		f.zones[z] = "UP"
		f.types[z] = defaultTypes(z)
	}
	f.zones["europe-west3-c"] = "DOWN"
	f.networks["default"] = f.newNetwork("default", true)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// provider returns a Provider that talks to the fake.
func (f *fakeCloud) provider() *Provider {
	p, err := newProvider(provider.Credentials{FieldProject: f.project})
	if err != nil {
		f.t.Fatal(err)
	}
	p.computeOpts = []option.ClientOption{option.WithEndpoint(f.srv.URL + "/compute/v1/"), option.WithoutAuthentication()}
	p.billingOpts = []option.ClientOption{option.WithEndpoint(f.srv.URL + "/billing/"), option.WithoutAuthentication()}
	p.poll = time.Millisecond
	p.catalogTimeout = 5 * time.Second
	return p
}

func mkType(zone, name string, cpus, memMB int64, arch string) *compute.MachineType {
	return &compute.MachineType{
		Name: name, GuestCpus: cpus, MemoryMb: memMB, Architecture: arch, Zone: zone,
		SelfLink: "https://www.googleapis.com/compute/v1/projects/" + fakeProject + "/zones/" + zone + "/machineTypes/" + name,
	}
}

func defaultTypes(zone string) []*compute.MachineType {
	shared := func(m *compute.MachineType) *compute.MachineType { m.IsSharedCpu = true; return m }
	lssd := mkType(zone, "c3-standard-4-lssd", 4, 16384, "X86_64")
	lssd.BundledLocalSsds = &compute.BundledLocalSsds{PartitionCount: 1, DefaultInterface: "NVME"}
	gpu := mkType(zone, "g2-standard-4", 4, 16384, "X86_64")
	gpu.Accelerators = []*compute.MachineTypeAccelerators{{GuestAcceleratorCount: 1, GuestAcceleratorType: "nvidia-l4"}}
	old := mkType(zone, "n2-standard-2", 2, 8192, "X86_64")
	old.Deprecated = &compute.DeprecationStatus{State: "DEPRECATED"}
	// The real API sends this object for types without local SSDs too.
	plain := mkType(zone, "c3-standard-4", 4, 16384, "X86_64")
	plain.BundledLocalSsds = &compute.BundledLocalSsds{}
	return []*compute.MachineType{
		shared(mkType(zone, "e2-micro", 2, 1024, "X86_64")),
		shared(mkType(zone, "e2-small", 2, 2048, "X86_64")),
		shared(mkType(zone, "e2-medium", 2, 4096, "X86_64")),
		mkType(zone, "e2-standard-2", 2, 8192, "X86_64"),
		mkType(zone, "e2-standard-4", 4, 16384, "X86_64"),
		mkType(zone, "e2-highcpu-8", 8, 8192, "X86_64"),
		old,
		mkType(zone, "n2-standard-8", 8, 32768, "X86_64"),
		mkType(zone, "n2d-standard-4", 4, 16384, "X86_64"),
		mkType(zone, "t2d-standard-4", 4, 16384, "X86_64"),
		plain,
		lssd,
		mkType(zone, "c3-standard-192-metal", 192, 786432, "X86_64"),
		mkType(zone, "c3d-highmem-4", 4, 32768, "X86_64"),
		mkType(zone, "n4-standard-4", 4, 16384, "X86_64"),
		mkType(zone, "c4-standard-4", 4, 15360, "X86_64"),
		mkType(zone, "c4a-standard-4", 4, 16384, "ARM64"),
		// No architecture field: the family table must know it.
		mkType(zone, "t2a-standard-4", 4, 16384, ""),
		mkType(zone, "n1-standard-1", 1, 3840, "X86_64"),
		mkType(zone, "m3-megamem-64", 64, 999424, "X86_64"),
		gpu,
	}
}

func (f *fakeCloud) base() string {
	return "https://www.googleapis.com/compute/v1/projects/" + f.project
}

func (f *fakeCloud) id() uint64 {
	f.nextID++
	return f.nextID
}

func (f *fakeCloud) newNetwork(name string, auto bool) *compute.Network {
	n := &compute.Network{
		Name: name, Id: f.id(), AutoCreateSubnetworks: auto,
		SelfLink: f.base() + "/global/networks/" + name,
	}
	if auto {
		n.Subnetworks = f.subnetsOf(name)
	}
	return n
}

func (f *fakeCloud) subnetsOf(network string) []string {
	seen := map[string]bool{}
	var out []string
	for z := range f.zones {
		r := regionOf(z)
		if !seen[r] {
			seen[r] = true
			out = append(out, f.base()+"/regions/"+r+"/subnetworks/"+network)
		}
	}
	sort.Strings(out)
	return out
}

// addForeign puts resources into the project that Salvo did not make.
func (f *fakeCloud) addForeignDisk(zone, name string, sizeGB int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.disks[zone] == nil {
		f.disks[zone] = map[string]*compute.Disk{}
	}
	f.disks[zone][name] = &compute.Disk{
		Name: name, SizeGb: sizeGB, Status: "READY", Id: f.id(),
		Zone: f.base() + "/zones/" + zone, SelfLink: f.base() + "/zones/" + zone + "/disks/" + name,
		Type:              f.base() + "/zones/" + zone + "/diskTypes/pd-balanced",
		CreationTimestamp: time.Now().Format(time.RFC3339Nano),
		Labels:            map[string]string{"team": "data"},
	}
}

func (f *fakeCloud) addForeignInstance(zone, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.instances[zone] == nil {
		f.instances[zone] = map[string]*compute.Instance{}
	}
	f.instances[zone][name] = &compute.Instance{
		Name: name, Id: f.id(), Status: "RUNNING",
		Zone: f.base() + "/zones/" + zone, SelfLink: f.base() + "/zones/" + zone + "/instances/" + name,
		MachineType:       f.base() + "/zones/" + zone + "/machineTypes/e2-standard-2",
		CreationTimestamp: time.Now().Format(time.RFC3339Nano),
	}
}

func (f *fakeCloud) addForeignImage(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[name] = &compute.Image{
		Name: name, Id: f.id(), Status: "READY", DiskSizeGb: 10,
		SelfLink:          f.base() + "/global/images/" + name,
		CreationTimestamp: time.Now().Format(time.RFC3339Nano),
	}
}

// calls returns the log lines that hold all the given parts.
func (f *fakeCloud) calls(parts ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
next:
	for _, l := range f.log {
		for _, p := range parts {
			if !strings.Contains(l, p) {
				continue next
			}
		}
		out = append(out, l)
	}
	return out
}

func (f *fakeCloud) lastInsert() *compute.Instance {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inserted) == 0 {
		f.t.Fatal("no instances.insert request was sent")
	}
	return f.inserted[len(f.inserted)-1]
}

// ---- HTTP ----

type apiErr struct {
	status  int
	reason  string
	message string
}

func bad(format string, a ...any) *apiErr {
	return &apiErr{400, "invalid", fmt.Sprintf(format, a...)}
}
func notFound(what string) *apiErr {
	return &apiErr{404, "notFound", "The resource '" + what + "' was not found"}
}
func exists(what string) *apiErr {
	return &apiErr{409, "alreadyExists", "The resource '" + what + "' already exists"}
}

func writeErr(w http.ResponseWriter, e *apiErr) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": e.status, "message": e.message,
		"errors": []map[string]string{{"message": e.message, "domain": "global", "reason": e.reason}},
	}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, r.Method+" "+r.URL.Path)

	if strings.HasPrefix(r.URL.Path, "/billing/") {
		f.serveBilling(w, r)
		return
	}
	if f.httpError != nil {
		if e := f.httpError(r.Method, r.URL.Path); e != nil {
			writeErr(w, &apiErr{e.status, e.reason, e.message})
			return
		}
	}
	if f.apiOff {
		writeErr(w, &apiErr{403, "accessNotConfigured",
			"Compute Engine API has not been used in project 123456789 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/compute.googleapis.com/overview?project=123456789 then retry."})
		return
	}
	prefix := "/compute/v1/projects/" + f.project
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeErr(w, notFound(r.URL.Path))
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
	var seg []string
	if rest != "" {
		seg = strings.Split(rest, "/")
	}
	if q := r.URL.Query().Get("filter"); q != "" {
		// The provider sends no list filter. The fake does not know any.
		f.filters = append(f.filters, q)
		writeErr(w, bad("Invalid value for field 'filter': '%s'. Invalid list filter expression.", q))
		return
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	res, e := f.route(r, seg, body)
	if e != nil {
		writeErr(w, e)
		return
	}
	// A request with a field mask gets those fields only, as in the real
	// API. So a test fails when the code reads a field that it did not ask
	// for.
	if mask := r.URL.Query().Get("fields"); mask != "" {
		raw, _ := json.Marshal(res)
		var generic any
		_ = json.Unmarshal(raw, &generic)
		res = applyMask(generic, parseMask(mask))
	}
	writeJSON(w, res)
}

// fieldMask is a parsed "fields" parameter: a(b,c),d. A nil mask of a name
// means the whole value.
type fieldMask map[string]fieldMask

func parseMask(s string) fieldMask {
	m, _ := parseMaskAt(s, 0)
	return m
}

func parseMaskAt(s string, i int) (fieldMask, int) {
	m := fieldMask{}
	name := ""
	flush := func() {
		if name != "" {
			if _, ok := m[name]; !ok {
				m[name] = nil
			}
		}
		name = ""
	}
	for i < len(s) {
		switch c := s[i]; c {
		case ',':
			flush()
			i++
		case '(':
			sub, next := parseMaskAt(s, i+1)
			m[name] = sub
			name = ""
			i = next
		case ')':
			flush()
			return m, i + 1
		default:
			name += string(c)
			i++
		}
	}
	flush()
	return m, i
}

func applyMask(v any, m fieldMask) any {
	if m == nil {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, sub := range m {
			if val, ok := x[k]; ok {
				out[k] = applyMask(val, sub)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = applyMask(x[i], m)
		}
		return out
	}
	return v
}

func (f *fakeCloud) route(r *http.Request, seg []string, body []byte) (any, *apiErr) {
	m := r.Method
	switch {
	case len(seg) == 0 && m == "GET":
		return &compute.Project{Name: f.project, Id: 123456789}, nil

	case len(seg) == 1 && seg[0] == "zones" && m == "GET":
		var names []string
		for z := range f.zones {
			names = append(names, z)
		}
		sort.Strings(names)
		from, to, next := f.page(r, len(names))
		l := &compute.ZoneList{NextPageToken: next}
		for _, z := range names[from:to] {
			l.Items = append(l.Items, &compute.Zone{Name: z, Status: f.zones[z], Region: f.base() + "/regions/" + regionOf(z)})
		}
		return l, nil

	case len(seg) == 2 && seg[0] == "aggregated" && m == "GET":
		return f.aggregated(r, seg[1])

	case len(seg) >= 2 && seg[0] == "global":
		return f.routeGlobal(r, seg[1:], body)

	case len(seg) >= 2 && seg[0] == "zones":
		zone := seg[1]
		if _, ok := f.zones[zone]; !ok {
			return nil, bad("Invalid value for field 'zone': '%s'. Unknown zone.", zone)
		}
		if len(seg) == 2 && m == "GET" {
			return &compute.Zone{Name: zone, Status: f.zones[zone]}, nil
		}
		return f.routeZone(r, zone, seg[2:], body)
	}
	return nil, notFound(r.URL.Path)
}

// page cuts a list into pages. The page token is the index of the next item.
func (f *fakeCloud) page(r *http.Request, n int) (from, to int, next string) {
	from, _ = strconv.Atoi(r.URL.Query().Get("pageToken"))
	if from > n {
		from = n
	}
	to = n
	if f.pageSize > 0 && from+f.pageSize < n {
		to = from + f.pageSize
		next = strconv.Itoa(to)
	}
	return from, to, next
}

func (f *fakeCloud) aggregated(r *http.Request, kind string) (any, *apiErr) {
	var zones []string
	for z := range f.zones {
		zones = append(zones, z)
	}
	sort.Strings(zones)
	from, to, next := f.page(r, len(zones))
	switch kind {
	case "instances":
		out := &compute.InstanceAggregatedList{Items: map[string]compute.InstancesScopedList{}, NextPageToken: next}
		for _, z := range zones[from:to] {
			var list []*compute.Instance
			for _, i := range f.instances[z] {
				list = append(list, i)
			}
			// A scope without results holds a warning and no list, as in
			// the real API.
			sl := compute.InstancesScopedList{Instances: list}
			if len(list) == 0 {
				sl.Warning = &compute.InstancesScopedListWarning{Code: "NO_RESULTS_ON_PAGE"}
			}
			out.Items["zones/"+z] = sl
		}
		return out, nil
	case "disks":
		out := &compute.DiskAggregatedList{Items: map[string]compute.DisksScopedList{}, NextPageToken: next}
		for _, z := range zones[from:to] {
			var list []*compute.Disk
			for _, d := range f.disks[z] {
				list = append(list, d)
			}
			sl := compute.DisksScopedList{Disks: list}
			if len(list) == 0 {
				sl.Warning = &compute.DisksScopedListWarning{Code: "NO_RESULTS_ON_PAGE"}
			}
			out.Items["zones/"+z] = sl
		}
		return out, nil
	}
	return nil, notFound("aggregated/" + kind)
}

// ---- operations ----

func (f *fakeCloud) newOp(kind, zone, target string, failure *compute.OperationError) *compute.Operation {
	id := f.id()
	op := &compute.Operation{
		Name: fmt.Sprintf("operation-%d", id), Id: id, OperationType: kind,
		Status: "RUNNING", TargetLink: target, Kind: "compute#operation",
	}
	if zone != "" {
		op.Zone = f.base() + "/zones/" + zone
	}
	if failure != nil {
		op.Error = failure
		op.HttpErrorStatusCode = 400
		op.HttpErrorMessage = "BAD REQUEST"
	}
	fo := &fakeOp{op: op}
	f.ops[op.Name] = fo
	if f.waitsToDone == 0 && !f.neverDone {
		op.Status = "DONE"
	}
	return op
}

func (f *fakeCloud) waitOp(name string) (any, *apiErr) {
	fo, ok := f.ops[name]
	if !ok {
		return nil, notFound("operations/" + name)
	}
	fo.waits++
	if !f.neverDone && fo.waits >= f.waitsToDone {
		fo.op.Status = "DONE"
		fo.op.Progress = 100
	}
	return fo.op, nil
}

func (f *fakeCloud) failureFor(kind, name string) *compute.OperationError {
	if f.opError == nil {
		return nil
	}
	return f.opError(kind, name)
}

// ---- global resources ----

var (
	nameRE  = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	labelRE = regexp.MustCompile(`^[a-z0-9_-]{0,63}$`)
	keyRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
)

func checkLabels(labels map[string]string) *apiErr {
	for k, v := range labels {
		if !keyRE.MatchString(k) || !labelRE.MatchString(v) {
			return bad("Invalid value for field 'labels': '%s=%s'. Label keys and values hold lower case letters, digits, underscores and dashes.", k, v)
		}
	}
	return nil
}

// ref resolves a full or partial resource URL to its parts after the
// project: ("zones", "europe-west4-a", "disks", "d1"). It accepts the three
// forms that the reference lists, and an own-project check.
func (f *fakeCloud) ref(url string) (project string, parts []string, e *apiErr) {
	orig := url
	for _, host := range []string{"https://www.googleapis.com/compute/v1/", "https://compute.googleapis.com/compute/v1/"} {
		url = strings.TrimPrefix(url, host)
	}
	if strings.Contains(url, "://") {
		return "", nil, bad("Invalid resource URL '%s'.", orig)
	}
	parts = strings.Split(strings.Trim(url, "/"), "/")
	project = f.project
	if len(parts) >= 2 && parts[0] == "projects" {
		project = parts[1]
		parts = parts[2:]
	}
	if len(parts) < 3 {
		return "", nil, bad("Invalid resource URL '%s'. It must be a full or partial URL.", orig)
	}
	return project, parts, nil
}

func (f *fakeCloud) routeGlobal(r *http.Request, seg []string, body []byte) (any, *apiErr) {
	m := r.Method
	kind := seg[0]
	name := ""
	if len(seg) > 1 {
		name = seg[1]
	}
	switch kind {
	case "operations":
		if len(seg) == 3 && seg[2] == "wait" && m == "POST" {
			return f.waitOp(name)
		}

	case "networks":
		switch {
		case len(seg) == 2 && m == "GET":
			n, ok := f.networks[name]
			if !ok {
				return nil, notFound("projects/" + f.project + "/global/networks/" + name)
			}
			// A new auto mode network gets its subnets a little later.
			if n.AutoCreateSubnetworks && len(n.Subnetworks) == 0 {
				if f.subnetLag > 0 {
					f.subnetLag--
				} else {
					n.Subnetworks = f.subnetsOf(name)
				}
			}
			return n, nil
		case len(seg) == 1 && m == "POST":
			var n compute.Network
			if err := json.Unmarshal(body, &n); err != nil {
				return nil, bad("bad JSON: %v", err)
			}
			if !nameRE.MatchString(n.Name) {
				return nil, bad("Invalid value for field 'resource.name': '%s'.", n.Name)
			}
			if _, ok := f.networks[n.Name]; ok {
				return nil, exists("projects/" + f.project + "/global/networks/" + n.Name)
			}
			if !strings.Contains(string(body), `"autoCreateSubnetworks"`) {
				return nil, bad("the fake refuses a legacy network: autoCreateSubnetworks is not set")
			}
			nn := f.newNetwork(n.Name, n.AutoCreateSubnetworks)
			nn.Description = n.Description
			if f.subnetLag > 0 {
				nn.Subnetworks = nil
			}
			f.networks[n.Name] = nn
			return f.newOp("insert", "", nn.SelfLink, nil), nil
		}

	case "firewalls":
		switch {
		case len(seg) == 2 && m == "GET":
			fw, ok := f.firewalls[name]
			if !ok {
				return nil, notFound("projects/" + f.project + "/global/firewalls/" + name)
			}
			return fw, nil
		case (len(seg) == 1 && m == "POST") || (len(seg) == 2 && m == "PUT"):
			var fw compute.Firewall
			if err := json.Unmarshal(body, &fw); err != nil {
				return nil, bad("bad JSON: %v", err)
			}
			if m == "PUT" {
				if _, ok := f.firewalls[name]; !ok {
					return nil, notFound("projects/" + f.project + "/global/firewalls/" + name)
				}
				if fw.Name != "" && fw.Name != name {
					return nil, bad("Invalid value for field 'resource.name'.")
				}
				fw.Name = name
			} else if _, ok := f.firewalls[fw.Name]; ok {
				return nil, exists("projects/" + f.project + "/global/firewalls/" + fw.Name)
			}
			if !nameRE.MatchString(fw.Name) {
				return nil, bad("Invalid value for field 'resource.name': '%s'.", fw.Name)
			}
			_, parts, e := f.ref(fw.Network)
			if e != nil {
				return nil, e
			}
			if parts[0] != "global" || parts[1] != "networks" || f.networks[parts[2]] == nil {
				return nil, bad("Invalid value for field 'resource.network': '%s'. The referenced network resource cannot be found.", fw.Network)
			}
			if len(fw.Allowed) == 0 {
				return nil, bad("Invalid value for field 'resource': a firewall needs allowed or denied rules.")
			}
			for _, a := range fw.Allowed {
				if a.IPProtocol == "" {
					return nil, bad("Invalid value for field 'resource.allowed[].IPProtocol': it is required.")
				}
				if len(a.Ports) > 0 && a.IPProtocol != "tcp" && a.IPProtocol != "udp" && a.IPProtocol != "sctp" {
					return nil, bad("Invalid value for field 'resource.allowed[].ports': ports are for tcp, udp and sctp only.")
				}
			}
			if len(fw.SourceRanges) == 0 && len(fw.SourceTags) == 0 {
				return nil, bad("the fake wants explicit source ranges")
			}
			fw.Id = f.id()
			fw.SelfLink = f.base() + "/global/firewalls/" + fw.Name
			fw.Network = f.networks[parts[2]].SelfLink
			f.firewalls[fw.Name] = &fw
			return f.newOp(strings.ToLower(m), "", fw.SelfLink, nil), nil
		}

	case "images":
		switch {
		case len(seg) == 1 && m == "GET":
			l := &compute.ImageList{}
			var names []string
			for n := range f.images {
				names = append(names, n)
			}
			sort.Strings(names)
			from, to, next := f.page(r, len(names))
			for _, n := range names[from:to] {
				l.Items = append(l.Items, f.images[n])
			}
			l.NextPageToken = next
			return l, nil
		case len(seg) == 2 && m == "GET":
			im, ok := f.images[name]
			if !ok {
				return nil, notFound("projects/" + f.project + "/global/images/" + name)
			}
			return im, nil
		case len(seg) == 2 && m == "DELETE":
			im, ok := f.images[name]
			if !ok {
				return nil, notFound("projects/" + f.project + "/global/images/" + name)
			}
			delete(f.images, name)
			return f.newOp("delete", "", im.SelfLink, nil), nil
		case len(seg) == 1 && m == "POST":
			return f.insertImage(body)
		}
	}
	return nil, notFound(r.URL.Path)
}

func (f *fakeCloud) insertImage(body []byte) (any, *apiErr) {
	var im compute.Image
	if err := json.Unmarshal(body, &im); err != nil {
		return nil, bad("bad JSON: %v", err)
	}
	if !nameRE.MatchString(im.Name) {
		return nil, bad("Invalid value for field 'resource.name': '%s'.", im.Name)
	}
	if _, ok := f.images[im.Name]; ok {
		return nil, exists("projects/" + f.project + "/global/images/" + im.Name)
	}
	if e := checkLabels(im.Labels); e != nil {
		return nil, e
	}
	if im.SourceDisk == "" {
		return nil, bad("Invalid value for field 'resource': an image needs sourceDisk, sourceImage, sourceSnapshot or rawDisk.")
	}
	proj, parts, e := f.ref(im.SourceDisk)
	if e != nil {
		return nil, e
	}
	if proj != f.project || len(parts) != 4 || parts[0] != "zones" || parts[2] != "disks" {
		return nil, bad("Invalid value for field 'resource.sourceDisk': '%s'.", im.SourceDisk)
	}
	d := f.disks[parts[1]][parts[3]]
	if d == nil {
		return nil, notFound("projects/" + f.project + "/zones/" + parts[1] + "/disks/" + parts[3])
	}
	for _, u := range d.Users {
		if inst := f.instances[parts[1]][last(u)]; inst != nil && inst.Status != "TERMINATED" {
			return nil, &apiErr{400, "resourceInUseByAnotherResource",
				"The disk resource '" + d.SelfLink + "' is already being used by '" + u + "'"}
		}
	}
	for _, loc := range im.StorageLocations {
		if _, known := regionPlaces[loc]; !known && loc != "eu" && loc != "us" && loc != "asia" {
			return nil, bad("Invalid value for field 'resource.storageLocations': '%s'.", loc)
		}
	}
	im.Id = f.id()
	im.SelfLink = f.base() + "/global/images/" + im.Name
	im.Status = "READY"
	im.DiskSizeGb = d.SizeGb
	im.ArchiveSizeBytes = 3 << 30
	im.Architecture = d.Architecture
	im.SourceDisk = d.SelfLink
	im.CreationTimestamp = time.Now().Format(time.RFC3339Nano)
	f.images[im.Name] = &im
	return f.newOp("insert", "", im.SelfLink, f.failureFor("images.insert", im.Name)), nil
}

// ---- zonal resources ----

// pdFamilies are the machine families that take Persistent Disk. The others
// take Hyperdisk only (from "Machine series support" in the disk reference).
var pdFamilies = map[string]bool{
	"e2": true, "n1": true, "n2": true, "n2d": true, "t2d": true, "t2a": true,
	"c2": true, "c2d": true, "c3": true, "c3d": true, "m3": true, "g2": true,
}

func (f *fakeCloud) routeZone(r *http.Request, zone string, seg []string, body []byte) (any, *apiErr) {
	m := r.Method
	if len(seg) == 0 {
		return nil, notFound(r.URL.Path)
	}
	kind := seg[0]
	name := ""
	if len(seg) > 1 {
		name = seg[1]
	}
	path := "projects/" + f.project + "/zones/" + zone + "/" + kind + "/" + name
	switch kind {
	case "operations":
		if len(seg) == 3 && seg[2] == "wait" && m == "POST" {
			return f.waitOp(name)
		}

	case "machineTypes":
		if len(seg) == 1 && m == "GET" {
			all := f.types[zone]
			from, to, next := f.page(r, len(all))
			return &compute.MachineTypeList{Items: all[from:to], NextPageToken: next}, nil
		}

	case "disks":
		d := f.disks[zone][name]
		switch {
		case len(seg) == 2 && m == "GET":
			if d == nil {
				return nil, notFound(path)
			}
			return d, nil
		case len(seg) == 2 && m == "DELETE":
			if d == nil {
				return nil, notFound(path)
			}
			if len(d.Users) > 0 {
				return nil, &apiErr{400, "resourceInUseByAnotherResource",
					"The disk resource '" + path + "' is already being used by '" + d.Users[0] + "'"}
			}
			delete(f.disks[zone], name)
			return f.newOp("delete", zone, d.SelfLink, nil), nil
		case len(seg) == 3 && seg[2] == "resize" && m == "POST":
			if d == nil {
				return nil, notFound(path)
			}
			var req compute.DisksResizeRequest
			if err := json.Unmarshal(body, &req); err != nil {
				return nil, bad("bad JSON: %v", err)
			}
			if req.SizeGb <= d.SizeGb {
				return nil, bad("Invalid value for field 'sizeGb': '%d'. New disk size must be larger than existing size '%d'.", req.SizeGb, d.SizeGb)
			}
			d.SizeGb = req.SizeGb
			return f.newOp("resize", zone, d.SelfLink, nil), nil
		case len(seg) == 1 && m == "POST":
			var nd compute.Disk
			if err := json.Unmarshal(body, &nd); err != nil {
				return nil, bad("bad JSON: %v", err)
			}
			if !nameRE.MatchString(nd.Name) {
				return nil, bad("Invalid value for field 'resource.name': '%s'.", nd.Name)
			}
			if f.disks[zone][nd.Name] != nil {
				return nil, exists("projects/" + f.project + "/zones/" + zone + "/disks/" + nd.Name)
			}
			if e := checkLabels(nd.Labels); e != nil {
				return nil, e
			}
			if nd.SizeGb < 10 {
				return nil, bad("Invalid value for field 'resource.sizeGb': '%d'. Disk size cannot be smaller than 10 GB.", nd.SizeGb)
			}
			typ, e := f.diskTypeOf(nd.Type, zone)
			if e != nil {
				return nil, e
			}
			if fail := f.failureFor("disks.insert", nd.Name); fail != nil {
				return f.newOp("insert", zone, "", fail), nil
			}
			f.putDisk(zone, &nd, typ)
			return f.newOp("insert", zone, f.disks[zone][nd.Name].SelfLink, nil), nil
		}

	case "instances":
		inst := f.instances[zone][name]
		switch {
		case len(seg) == 2 && m == "GET":
			if inst == nil {
				return nil, notFound(path)
			}
			return inst, nil
		case len(seg) == 2 && m == "DELETE":
			if inst == nil {
				return nil, notFound(path)
			}
			f.removeInstance(zone, inst)
			return f.newOp("delete", zone, inst.SelfLink, nil), nil
		case len(seg) == 3 && seg[2] == "stop" && m == "POST":
			if inst == nil {
				return nil, notFound(path)
			}
			inst.Status = "TERMINATED"
			return f.newOp("stop", zone, inst.SelfLink, nil), nil
		case len(seg) == 1 && m == "POST":
			return f.insertInstance(zone, body)
		}
	}
	return nil, notFound(r.URL.Path)
}

func (f *fakeCloud) diskTypeOf(url, zone string) (string, *apiErr) {
	if url == "" {
		return "pd-standard", nil
	}
	proj, parts, e := f.ref(url)
	if e != nil {
		return "", e
	}
	if proj != f.project || len(parts) != 4 || parts[0] != "zones" || parts[1] != zone || parts[2] != "diskTypes" {
		return "", bad("Invalid value for field 'resource.type': '%s'. The disk type must be a URL in the zone of the disk.", url)
	}
	switch parts[3] {
	case "pd-balanced", "pd-ssd", "pd-standard", "hyperdisk-balanced":
		return parts[3], nil
	}
	return "", bad("Invalid value for field 'resource.type': '%s'. The referenced diskType resource cannot be found.", url)
}

func (f *fakeCloud) putDisk(zone string, d *compute.Disk, typ string) {
	if f.disks[zone] == nil {
		f.disks[zone] = map[string]*compute.Disk{}
	}
	d.Id = f.id()
	d.Status = "READY"
	d.Zone = f.base() + "/zones/" + zone
	d.SelfLink = f.base() + "/zones/" + zone + "/disks/" + d.Name
	d.Type = f.base() + "/zones/" + zone + "/diskTypes/" + typ
	d.CreationTimestamp = time.Now().Format(time.RFC3339Nano)
	f.disks[zone][d.Name] = d
}

func (f *fakeCloud) removeInstance(zone string, inst *compute.Instance) {
	delete(f.instances[zone], inst.Name)
	for _, ad := range inst.Disks {
		dn := last(ad.Source)
		d := f.disks[zone][dn]
		if d == nil {
			continue
		}
		if ad.AutoDelete {
			delete(f.disks[zone], dn)
			continue
		}
		var users []string
		for _, u := range d.Users {
			if last(u) != inst.Name {
				users = append(users, u)
			}
		}
		d.Users = users
	}
}

func (f *fakeCloud) insertInstance(zone string, body []byte) (any, *apiErr) {
	var in compute.Instance
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, bad("bad JSON: %v", err)
	}
	// Keep the request as it came, apart from the instance that is stored.
	var asSent compute.Instance
	_ = json.Unmarshal(body, &asSent)
	f.inserted = append(f.inserted, &asSent)
	self := f.base() + "/zones/" + zone + "/instances/" + in.Name
	if !nameRE.MatchString(in.Name) {
		return nil, bad("Invalid value for field 'resource.name': '%s'.", in.Name)
	}
	if f.instances[zone][in.Name] != nil {
		return nil, exists("projects/" + f.project + "/zones/" + zone + "/instances/" + in.Name)
	}
	if e := checkLabels(in.Labels); e != nil {
		return nil, e
	}

	// Machine type.
	proj, parts, e := f.ref(in.MachineType)
	if e != nil {
		return nil, e
	}
	if proj != f.project || len(parts) != 4 || parts[0] != "zones" || parts[1] != zone || parts[2] != "machineTypes" {
		return nil, bad("Invalid value for field 'resource.machineType': '%s'. Machine type must be a URL in the zone of the instance.", in.MachineType)
	}
	var mtype *compute.MachineType
	for _, t := range f.types[zone] {
		if t.Name == parts[3] {
			mtype = t
		}
	}
	if mtype == nil {
		return nil, bad("Invalid value for field 'resource.machineType': '%s'. Machine type with name '%s' does not exist in zone '%s'.", in.MachineType, parts[3], zone)
	}
	fam := familyOf(mtype.Name)
	arch := mtype.Architecture
	if arch == "" {
		arch = "X86_64"
		if archOfType(mtype.Name) == provider.ArchARM64 {
			arch = "ARM64"
		}
	}

	// Network.
	if len(in.NetworkInterfaces) != 1 {
		return nil, bad("Invalid value for field 'resource.networkInterfaces': an instance needs one network interface.")
	}
	nic := in.NetworkInterfaces[0]
	_, np, e := f.ref(nic.Network)
	if e != nil {
		return nil, e
	}
	if len(np) != 3 || np[0] != "global" || np[1] != "networks" || f.networks[np[2]] == nil {
		return nil, bad("Invalid value for field 'resource.networkInterfaces[0].network': '%s'. The referenced network resource cannot be found.", nic.Network)
	}
	net := f.networks[np[2]]
	hasSubnet := false
	for _, s := range net.Subnetworks {
		hasSubnet = hasSubnet || strings.Contains(s, "/regions/"+regionOf(zone)+"/")
	}
	if !hasSubnet {
		return nil, bad("Invalid value for field 'resource.networkInterfaces[0]': the network has no subnetwork in the region.")
	}
	for _, ac := range nic.AccessConfigs {
		if ac.Type != "" && ac.Type != "ONE_TO_ONE_NAT" {
			return nil, bad("Invalid value for field 'accessConfigs[0].type': '%s'.", ac.Type)
		}
		if ac.NatIP != "" {
			return nil, bad("the fake has no static addresses")
		}
	}

	// Metadata.
	seen := map[string]bool{}
	if in.Metadata != nil {
		for _, it := range in.Metadata.Items {
			if it.Key == "" || seen[it.Key] || it.Value == nil {
				return nil, bad("Invalid value for field 'resource.metadata': key '%s' is empty, double or has no value.", it.Key)
			}
			seen[it.Key] = true
			if len(*it.Value) > 256*1024 {
				return nil, bad("Invalid value for field 'resource.metadata': the value of '%s' is too large.", it.Key)
			}
		}
	}

	// Scheduling.
	if s := in.Scheduling; s != nil && s.ProvisioningModel == "SPOT" {
		if s.AutomaticRestart != nil && *s.AutomaticRestart {
			return nil, bad("Invalid value for field 'resource.scheduling.automaticRestart': 'true'. Spot instances cannot restart.")
		}
		if s.OnHostMaintenance != "" && s.OnHostMaintenance != "TERMINATE" {
			return nil, bad("Invalid value for field 'resource.scheduling.onHostMaintenance': '%s'.", s.OnHostMaintenance)
		}
	} else if s != nil && s.InstanceTerminationAction != "" {
		return nil, bad("Invalid value for field 'resource.scheduling.instanceTerminationAction': only for Spot.")
	}

	// Service account.
	for _, sa := range in.ServiceAccounts {
		if sa.Email != "default" && !strings.Contains(sa.Email, "@") {
			return nil, bad("Invalid value for field 'resource.serviceAccounts[0].email': '%s'.", sa.Email)
		}
		if len(sa.Scopes) == 0 {
			return nil, bad("Invalid value for field 'resource.serviceAccounts[0].scopes': it is required.")
		}
		for _, sc := range sa.Scopes {
			if !strings.HasPrefix(sc, "https://www.googleapis.com/auth/") {
				return nil, bad("Invalid value for field 'resource.serviceAccounts[0].scopes[0]': '%s'.", sc)
			}
		}
	}

	// Disks.
	boots := 0
	devices := map[string]bool{}
	var made []*compute.Disk
	var attached []*compute.AttachedDisk
	for i, ad := range in.Disks {
		if ad.DeviceName != "" && devices[ad.DeviceName] {
			return nil, bad("Invalid value for field 'resource.disks[%d].deviceName': '%s' is used twice.", i, ad.DeviceName)
		}
		devices[ad.DeviceName] = true
		out := &compute.AttachedDisk{
			Boot: ad.Boot, AutoDelete: ad.AutoDelete, DeviceName: ad.DeviceName, Index: int64(i),
			Mode: "READ_WRITE", Type: "PERSISTENT", Interface: "SCSI", Kind: "compute#attachedDisk",
		}
		if ad.Boot {
			boots++
		}
		switch {
		case ad.InitializeParams != nil && ad.Source != "":
			return nil, bad("Invalid value for field 'resource.disks[%d]': give source or initializeParams, not both.", i)
		case ad.InitializeParams != nil:
			ip := ad.InitializeParams
			typ, e := f.diskTypeOf(ip.DiskType, zone)
			if e != nil {
				return nil, e
			}
			if strings.HasPrefix(typ, "pd-") && !pdFamilies[fam] {
				return nil, bad("[%s] features are not compatible for creating instance.", typ)
			}
			if strings.HasPrefix(typ, "hyperdisk-") && pdFamilies[fam] && fam != "c3" && fam != "c3d" && fam != "n2" && fam != "n2d" {
				return nil, bad("[%s] features are not compatible for creating instance.", typ)
			}
			if e := checkLabels(ip.Labels); e != nil {
				return nil, e
			}
			imgArch, size, e := f.imageOf(ip.SourceImage)
			if e != nil {
				return nil, e
			}
			if imgArch != "" && imgArch != arch {
				return nil, bad("Invalid value for field 'resource.disks[%d]': the image is %s and the machine type is %s.", i, imgArch, arch)
			}
			if ip.DiskSizeGb != 0 && ip.DiskSizeGb < size {
				return nil, bad("Invalid value for field 'resource.disks[%d].initializeParams.diskSizeGb': '%d'. Requested disk size cannot be smaller than the image size (%d GB)", i, ip.DiskSizeGb, size)
			}
			dn := ip.DiskName
			if dn == "" {
				dn = in.Name
			}
			if f.disks[zone][dn] != nil {
				return nil, exists("projects/" + f.project + "/zones/" + zone + "/disks/" + dn)
			}
			sz := ip.DiskSizeGb
			if sz == 0 {
				sz = size
			}
			nd := &compute.Disk{Name: dn, SizeGb: sz, Labels: ip.Labels, Architecture: arch, Users: []string{self}}
			nd.Type = typ
			made = append(made, nd)
			out.Source = f.base() + "/zones/" + zone + "/disks/" + dn
			out.DiskSizeGb = sz
			out.Architecture = arch
		case ad.Source != "":
			proj, parts, e := f.ref(ad.Source)
			if e != nil {
				return nil, e
			}
			if proj != f.project || len(parts) != 4 || parts[0] != "zones" || parts[1] != zone || parts[2] != "disks" {
				return nil, bad("Invalid value for field 'resource.disks[%d].source': '%s'. The disk must be in the zone of the instance.", i, ad.Source)
			}
			d := f.disks[zone][parts[3]]
			if d == nil {
				return nil, notFound("projects/" + f.project + "/zones/" + zone + "/disks/" + parts[3])
			}
			if len(d.Users) > 0 {
				return nil, &apiErr{400, "resourceInUseByAnotherResource",
					"The disk resource '" + d.SelfLink + "' is already being used by '" + d.Users[0] + "'"}
			}
			if strings.HasPrefix(last(d.Type), "pd-") && !pdFamilies[fam] {
				return nil, bad("[%s] features are not compatible for creating instance.", last(d.Type))
			}
			out.Source = d.SelfLink
			out.DiskSizeGb = d.SizeGb
		default:
			return nil, bad("Invalid value for field 'resource.disks[%d]': a disk needs source or initializeParams.", i)
		}
		attached = append(attached, out)
	}
	if boots != 1 {
		return nil, bad("Invalid value for field 'resource.disks': an instance needs exactly one boot disk.")
	}

	if fail := f.failureFor("instances.insert", in.Name); fail != nil {
		return f.newOp("insert", zone, self, fail), nil
	}

	// All checks passed: make the disks and the instance.
	for _, nd := range made {
		typ := nd.Type
		f.putDisk(zone, nd, typ)
	}
	for _, ad := range attached {
		if d := f.disks[zone][last(ad.Source)]; d != nil && len(d.Users) == 0 {
			d.Users = []string{self}
		}
	}
	f.nextIP++
	for _, ac := range nic.AccessConfigs {
		ac.NatIP = fmt.Sprintf("203.0.113.%d", f.nextIP)
		ac.Kind = "compute#accessConfig"
		if ac.NetworkTier == "" {
			ac.NetworkTier = "PREMIUM"
		}
	}
	nic.Network = net.SelfLink
	nic.Subnetwork = f.base() + "/regions/" + regionOf(zone) + "/subnetworks/" + net.Name
	nic.NetworkIP = "10.164.0.2"
	nic.Name = "nic0"
	in.Id = f.id()
	in.SelfLink = self
	in.Zone = f.base() + "/zones/" + zone
	in.MachineType = mtype.SelfLink
	in.Status = "RUNNING"
	in.Disks = attached
	in.CreationTimestamp = time.Now().Format(time.RFC3339Nano)
	if f.instances[zone] == nil {
		f.instances[zone] = map[string]*compute.Instance{}
	}
	f.instances[zone][in.Name] = &in
	return f.newOp("insert", zone, self, nil), nil
}

// imageOf resolves the source image of a new boot disk and returns its
// architecture and its size in GB.
func (f *fakeCloud) imageOf(url string) (arch string, sizeGB int64, e *apiErr) {
	if url == "" {
		return "", 0, bad("Invalid value for field 'resource.disks[0].initializeParams': a new boot disk needs sourceImage or sourceSnapshot.")
	}
	proj, parts, e := f.ref(url)
	if e != nil {
		return "", 0, e
	}
	if parts[0] != "global" || parts[1] != "images" {
		return "", 0, bad("Invalid value for field 'sourceImage': '%s'.", url)
	}
	if proj == "ubuntu-os-cloud" {
		if len(parts) == 4 && parts[2] == "family" {
			switch parts[3] {
			case "ubuntu-2404-lts-amd64":
				return "X86_64", 10, nil
			case "ubuntu-2404-lts-arm64":
				return "ARM64", 10, nil
			}
		}
		return "", 0, notFound(url)
	}
	if proj != f.project || len(parts) != 3 {
		return "", 0, notFound(url)
	}
	im := f.images[parts[2]]
	if im == nil {
		return "", 0, notFound("projects/" + f.project + "/global/images/" + parts[2])
	}
	return im.Architecture, im.DiskSizeGb, nil
}

// ---- billing ----

func (f *fakeCloud) serveBilling(w http.ResponseWriter, r *http.Request) {
	f.skuCalls++
	if f.billingStatus != 0 {
		writeErr(w, &apiErr{f.billingStatus, "accessNotConfigured",
			"Cloud Billing API has not been used in project 123456789 before or it is disabled."})
		return
	}
	if r.URL.Path != "/billing/v1/services/6F81-5844-456A/skus" || r.Method != "GET" {
		writeErr(w, notFound(r.URL.Path))
		return
	}
	if r.URL.Query().Get("currencyCode") != "USD" {
		writeErr(w, bad("the fake wants currencyCode=USD"))
		return
	}
	from, to, next := f.page(r, len(f.skus))
	var res any = &cloudbilling.ListSkusResponse{Skus: f.skus[from:to], NextPageToken: next}
	if mask := r.URL.Query().Get("fields"); mask != "" {
		raw, _ := json.Marshal(res)
		var generic any
		_ = json.Unmarshal(raw, &generic)
		res = applyMask(generic, parseMask(mask))
	}
	writeJSON(w, res)
}

// mkSKU builds one SKU as the catalog returns it.
func mkSKU(desc, family, group, usage, unit string, price float64, regions ...string) *cloudbilling.Sku {
	units := int64(price)
	nanos := int64((price-float64(units))*1e9 + 0.5)
	return &cloudbilling.Sku{
		Description:    desc,
		Category:       &cloudbilling.Category{ServiceDisplayName: "Compute Engine", ResourceFamily: family, ResourceGroup: group, UsageType: usage},
		ServiceRegions: regions,
		PricingInfo: []*cloudbilling.PricingInfo{{PricingExpression: &cloudbilling.PricingExpression{
			UsageUnit:   unit,
			TieredRates: []*cloudbilling.TierRate{{UnitPrice: &cloudbilling.Money{CurrencyCode: "USD", Units: units, Nanos: nanos}}},
		}}},
	}
}
