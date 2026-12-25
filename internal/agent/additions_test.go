package agent

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

func TestCPUBusy(t *testing.T) {
	tests := []struct {
		avg    float64
		cpus   int
		busy   bool
		detail string
	}{
		// More than 15 % of all processors.
		{20, 2, true, "the processors are 20 % busy"},
		{15.1, 16, true, "the processors are 15 % busy"},
		{15, 2, false, ""},
		{14, 2, false, ""},
		{2, 2, false, ""},
		// One thread on a large server is a small share of all processors,
		// and it must still keep the server up.
		{6.25, 16, true, "a job keeps 1.0 of the 16 processors busy"},
		{4.4, 16, true, "a job keeps 0.7 of the 16 processors busy"},
		{4.3, 16, false, ""},
		{8.75, 8, true, "a job keeps 0.7 of the 8 processors busy"},
		{8, 8, false, ""},
		{1.5, 64, true, "a job keeps 1.0 of the 64 processors busy"},
		{1, 64, false, ""},
		// On a small server the first rule is the lower bar.
		{14, 4, false, ""},
		{16, 4, true, "the processors are 16 % busy"},
		{0, 0, false, ""},
	}
	for _, tc := range tests {
		busy, detail := cpuBusy(tc.avg, tc.cpus)
		if busy != tc.busy || detail != tc.detail {
			t.Errorf("cpuBusy(%v %%, %d processors) = %v %q, want %v %q", tc.avg, tc.cpus, busy, detail, tc.busy, tc.detail)
		}
	}
}

// One busy thread on 16 processors keeps the server up in the watch loop.
func TestWatchSingleThreadOnLargeServer(t *testing.T) {
	te := runningServer(t, "gcp")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Add(-time.Hour).Unix()))
	te.arm(agentapi.Arm{Type: "c3-16", Hourly: 1, Currency: "USD", BillingUnit: "second", Created: testStart.Add(-time.Hour)})
	w := newWatcher(te.Env)
	busy, idle := 0, 0
	run := func(mins int, cores float64) {
		for i := 0; i < mins*4; i++ {
			// 16 processors, 100 ticks per second each, 15 seconds.
			busy += int(1500 * cores)
			idle += int(1500 * (16 - cores))
			var b strings.Builder
			fmt.Fprintf(&b, "cpu  %d 0 0 %d 0 0 0 0 0 0\n", busy, idle)
			for c := 0; c < 16; c++ {
				fmt.Fprintf(&b, "cpu%d %d 0 0 %d 0 0 0 0 0 0\n", c, busy/16, idle/16)
			}
			te.write("/proc/stat", b.String())
			w.tick()
			te.clock.Add(15 * time.Second)
		}
	}
	run(8, 1.0) // one thread, 6 % of all processors
	st := te.Status()
	if !st.Idle.Active || len(st.Idle.Reasons) != 1 || st.Idle.Reasons[0].Kind != agentapi.ReasonCPU ||
		st.Idle.Reasons[0].Detail != "a job keeps 1.0 of the 16 processors busy" {
		t.Fatalf("one busy thread: %+v", st.Idle)
	}
	run(8, 0.2) // background noise
	if st := te.Status(); st.Idle.Active {
		t.Errorf("background noise keeps the server up: %+v", st.Idle.Reasons)
	}
}

func TestSetTimezone(t *testing.T) {
	te := newTestEnv(t)
	te.write("/usr/share/zoneinfo/Europe/Berlin", "TZif-berlin")
	te.write("/usr/share/zoneinfo/Etc/UTC", "TZif-utc")
	te.write("/etc/timezone", "Etc/UTC\n")
	if err := os.Symlink("/usr/share/zoneinfo/Etc/UTC", te.P("/etc/localtime")); err != nil {
		t.Fatal(err)
	}
	link := func() string {
		l, err := os.Readlink(te.P("/etc/localtime"))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	te.setTimezone("Europe/Berlin")
	if link() != "/usr/share/zoneinfo/Europe/Berlin" || te.read("/etc/timezone") != "Europe/Berlin\n" {
		t.Errorf("zone = %q, %q", link(), te.read("/etc/timezone"))
	}
	if !strings.Contains(te.errOut.String(), "set the time zone to Europe/Berlin") {
		t.Errorf("log = %q", te.errOut.String())
	}
	// A second run changes nothing and logs nothing.
	te.errOut.Reset()
	te.setTimezone("Europe/Berlin")
	if te.errOut.Len() != 0 {
		t.Errorf("second run logged %q", te.errOut.String())
	}
	// A name that is unknown, or that is a path out of the folder, leaves
	// the clock alone.
	te.write("/usr/share/secret", "x")
	for _, bad := range []string{"Mars/Olympus", "../secret", "Europe/../../secret", "/etc/passwd", "Europe/", "Europe", "a b"} {
		te.setTimezone(bad)
		if link() != "/usr/share/zoneinfo/Europe/Berlin" {
			t.Errorf("the zone %q changed the clock to %q", bad, link())
		}
	}
	// No zone in the machine config means UTC.
	te.setTimezone("")
	if link() != "/usr/share/zoneinfo/Etc/UTC" || te.read("/etc/timezone") != "Etc/UTC\n" {
		t.Errorf("empty zone = %q", link())
	}

	// prepare sets the zone from the machine config.
	pe := prepareEnv(t, strings.Replace(serverMachine(), `"role":"server"`, `"role":"server","timezone":"America/New_York"`, 1))
	pe.write("/usr/share/zoneinfo/America/New_York", "TZif-ny")
	pe.write(testDevice, "ext4")
	pe.run.on("blkid", func(Cmd) (Result, error) { return Result{Stdout: "TYPE=ext4\n"}, nil })
	if err := pe.Prepare(); err != nil {
		t.Fatal(err)
	}
	if l, _ := os.Readlink(pe.P("/etc/localtime")); l != "/usr/share/zoneinfo/America/New_York" {
		t.Errorf("prepare set the zone to %q", l)
	}
}

// With a zone set, the sentences name clock times in that zone and without
// a zone name. Without one they say UTC.
func TestSummaryClockTimes(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	created := time.Date(2026, 12, 16, 0, 5, 0, 0, time.UTC)
	keep := time.Date(2026, 12, 16, 1, 58, 0, 0, time.UTC)
	in := DecideInput{
		Booted: created, Armed: true,
		Arm:        agentapi.Arm{BillingUnit: "hour", Created: created},
		Policy:     agentapi.IdlePolicy{Minutes: 30},
		KeepUntil:  &keep,
		LastActive: created,
	}
	in.Now = time.Date(2026, 12, 16, 0, 30, 0, 0, time.UTC)
	if got := Decide(in).Summary; got != "`salvo keep` holds it until 01:58 UTC." {
		t.Errorf("without a zone: %q", got)
	}
	in.Now = in.Now.In(berlin)
	if got := Decide(in).Summary; got != "`salvo keep` holds it until 02:58." {
		t.Errorf("with a zone: %q", got)
	}
	in.KeepUntil = nil
	in.Now = time.Date(2026, 12, 16, 0, 40, 0, 0, time.UTC).In(berlin)
	if got := Decide(in).Summary; got != "Idle for 35 min. Deletes itself at 01:56 if it stays idle." {
		t.Errorf("idle, with a zone: %q", got)
	}
}

func TestMoney(t *testing.T) {
	for _, tc := range []struct {
		amount   float64
		currency string
		digits   int
		want     string
	}{
		{0.03, "EUR", 2, "€ 0.03"},
		{0.0064, "EUR", 3, "€ 0.006"},
		{0.112, "EUR", 3, "€ 0.112"},
		{0.03, "USD", 2, "$0.03"},
		{0.31, "USD", 3, "$0.310"},
		{1.5, "GBP", 2, "£1.50"},
		{0.03, "CHF", 2, "0.03 CHF"},
		{0.03, "", 2, "0.03"},
	} {
		if got := money(tc.amount, tc.currency, tc.digits); got != tc.want {
			t.Errorf("money(%v, %q, %d) = %q, want %q", tc.amount, tc.currency, tc.digits, got, tc.want)
		}
	}
	// `salvo status` on the server.
	te := runningServer(t, "hetzner")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Add(-90*time.Minute).Unix()))
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.0064, Currency: "EUR", BillingUnit: "hour", Created: testStart.Add(-90 * time.Minute),
		Secrets: map[string]string{"token": fakeToken}})
	if err := te.printStatus(false); err != nil {
		t.Fatal(err)
	}
	if out := te.out.String(); !strings.Contains(out, "Cost so far: € 0.01 (€ 0.006 per hour, paid until 12:30 UTC).") {
		t.Errorf("status:\n%s", out)
	}
	te.out.Reset()
	te.euid = 0
	te.appendSession(agentapi.SessionRecord{Type: "cx23", Start: testStart, End: testStart.Add(time.Hour), BilledSeconds: 3600, Cost: 0.0064, Currency: "EUR", Reason: "idle 30 min"})
	if err := te.printSessions(false); err != nil {
		t.Fatal(err)
	}
	if out := te.out.String(); !strings.Contains(out, "€ 0.01  idle 30 min") {
		t.Errorf("sessions:\n%s", out)
	}
}

// After `stop --no-delete` the caller deletes the server. When it does not,
// the agent does, 15 minutes later.
func TestStopFallback(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Add(-20*time.Minute).Unix()))
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: testStart.Add(-20 * time.Minute),
		Secrets: map[string]string{"token": fakeToken}})
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "7")
	deletes, fail := 0, true
	te.web.route("DELETE https://api.hetzner.cloud/v1/servers/7", func(*http.Request) (int, string) {
		deletes++
		if fail {
			return 500, `{"error":{"message":"internal error"}}`
		}
		return 200, "{}"
	})
	w := newWatcher(te.Env)
	run := func(d time.Duration) {
		for end := te.clock.Now().Add(d); te.clock.Now().Before(end); te.clock.Add(15 * time.Second) {
			w.tick()
		}
	}
	run(time.Minute)
	if err := te.Stop(StopOptions{Reason: "salvo down", NoDelete: true}); err != nil {
		t.Fatal(err)
	}
	stopped := te.clock.Now()
	calls := len(te.run.calls)

	// The caller has 15 minutes.
	run(14 * time.Minute)
	if deletes != 0 {
		t.Fatalf("deleted %v after the stop", te.clock.Now().Sub(stopped))
	}
	st := te.Status()
	if st.Idle.StopAt == nil || !st.Idle.StopAt.Equal(stopped.Add(15*time.Minute)) || len(st.Problems) != 0 ||
		!strings.Contains(st.Idle.Summary, "If nobody deletes it, it deletes itself at 12:16 UTC.") {
		t.Errorf("status while waiting: stop_at %v, problems %q, summary %q", st.Idle.StopAt, st.Problems, st.Idle.Summary)
	}

	// Nobody came. The agent deletes the server, with the retries of a
	// normal delete, and says so loudly when that fails.
	run(2 * time.Minute)
	if deletes != 4 {
		t.Fatalf("delete calls = %d, want 4 tries", deletes)
	}
	st = te.Status()
	if len(st.Problems) != 1 || !strings.Contains(st.Problems[0], "could not delete itself") || !strings.Contains(st.Problems[0], "internal error") {
		t.Errorf("problems after the failed delete = %q", st.Problems)
	}
	// The services were down already: no second shutdown, no second record.
	for _, c := range te.run.calls[calls:] {
		for _, bad := range []string{"umount", "systemctl stop", "loginctl", "pkill", "runuser"} {
			if strings.HasPrefix(c, bad) {
				t.Errorf("the fallback ran: %s", c)
			}
		}
	}
	// One record, from the stop itself.
	if recs, _ := te.readSessions(); len(recs) != 1 {
		t.Errorf("sessions = %+v", recs)
	}
	// It tries again every 5 minutes, and then it works.
	fail = false
	run(6 * time.Minute)
	if s, _ := te.loadStop(); s.Phase != phaseDeleting || s.Reason != "salvo down" {
		t.Errorf("stop state = %+v", s)
	}
	if deletes != 5 {
		t.Errorf("delete calls = %d, want 5", deletes)
	}

	// The time is a setting, for tests on a real server.
	te2 := runningServer(t, "hetzner")
	te2.write(tuningFile, "SALVO_STOP_FALLBACK=40s\n")
	if te2.tuning().StopFallback != 40*time.Second || defaultTuning().StopFallback != 15*time.Minute {
		t.Errorf("tuning = %+v", te2.tuning())
	}
}

func TestDeleteAzureRules(t *testing.T) {
	te := runningServer(t, "azure")
	const id = "/subscriptions/1/resourceGroups/salvo/providers/Microsoft.Compute/virtualMachines/salvo-ci"
	te.web.text("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F", 200, `{"access_token":"T"}`)
	te.web.text("GET http://169.254.169.254/metadata/instance/compute/resourceId?api-version=2021-02-01&format=text", 200, id)
	del := "DELETE https://management.azure.com" + id + "?api-version=" + azureComputeAPI + "&forceDeletion=true"
	m, _ := te.loadMachine()

	// 401: the token was refused; a new try gets a new token.
	answers := []int{401, 409, 202}
	tokens := 0
	te.web.route("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F", func(*http.Request) (int, string) {
		tokens++
		return 200, `{"access_token":"T"}`
	})
	te.web.route(del, func(*http.Request) (int, string) {
		a := answers[0]
		answers = answers[1:]
		return a, `{"error":{"code":"X","message":"not now"}}`
	})
	if err := te.deleteWithRetry(selfDelete{Machine: m}); err != nil {
		t.Fatalf("401, 409, then 202: %v", err)
	}
	if tokens != 3 {
		t.Errorf("tokens fetched = %d, want one per try", tokens)
	}
	// 403 names the role and is not tried again at once.
	te.web.text(del, 403, `{"error":{"code":"AuthorizationFailed","message":"no authorization"}}`)
	start := te.clock.Now()
	err := te.deleteWithRetry(selfDelete{Machine: m})
	if err == nil || !strings.Contains(err.Error(), "Virtual Machine Contributor") || te.clock.Now().Sub(start) != 0 {
		t.Errorf("403: %v after %v", err, te.clock.Now().Sub(start))
	}
}
