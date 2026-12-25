package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const fakeToken = "hc-SECRET-token-value"

// runningServer is a fake server that is up, with its volume mounted.
func runningServer(t *testing.T, provider string) *testEnv {
	t.Helper()
	te := newTestEnv(t)
	te.write(agentapi.MachineFile, `{"name":"ci","provider":"`+provider+`","user":"robin","role":"server","idle":{"minutes":30}}`)
	te.write("/proc/mounts", "/dev/sda1 / ext4 rw 0 0\n")
	te.mount("/dev/sdb", "/home")
	te.mount("/home/.salvo/docker", "/var/lib/docker")
	te.mount("/scratch/containerd", "/var/lib/containerd")
	te.mount("/home/.salvo/tailscale", "/var/lib/tailscale")
	te.fakeMounts()
	if err := te.makeRunDirs(); err != nil {
		t.Fatal(err)
	}
	te.write(bootedFile, "1797422460\n") // 12:01 on the test day minus 2 h, see below
	if err := os.MkdirAll(te.P(agentapi.StateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	return te
}

// arm sends an Arm document as the CLI does.
func (te *testEnv) arm(arm agentapi.Arm) {
	te.t.Helper()
	b, _ := json.Marshal(arm)
	if err := te.ArmFrom(strings.NewReader(string(b))); err != nil {
		te.t.Fatalf("arm: %v", err)
	}
	te.out.Reset()
}

func TestArm(t *testing.T) {
	te := runningServer(t, "hetzner")
	created := testStart.Add(-100 * time.Minute)
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: created, ServerID: "42",
		Secrets: map[string]string{"token": fakeToken}})

	// The secret is on the volume, for root only, and nowhere else.
	if fi, err := os.Stat(te.P(agentapi.SecretsFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secrets file: %v, %v", fi, err)
	}
	if !strings.Contains(te.read(agentapi.SecretsFile), fakeToken) {
		t.Error("the token is not in the secrets file")
	}
	armText := te.read(armFile)
	if strings.Contains(armText, fakeToken) || strings.Contains(armText, `"secrets"`) {
		t.Errorf("the Arm file holds the secret:\n%s", armText)
	}
	if !te.armHasSecret("token") {
		t.Error("the Arm file does not name the secret")
	}
	arm, armed := te.loadArm()
	if !armed || arm.Type != "cx23" || !arm.Created.Equal(created) || arm.Secrets != nil {
		t.Errorf("loadArm = %+v, %v", arm, armed)
	}

	// Bad input never echoes the input, which can hold a secret.
	err := te.ArmFrom(strings.NewReader(`{"secrets":{"token":"` + fakeToken + `"`))
	if err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Errorf("bad input: %v", err)
	}
	if err := te.ArmFrom(strings.NewReader(`{"billing_unit":"day"}`)); err == nil {
		t.Error("want an error for an unknown billing unit")
	}
	// Only root may arm.
	te.euid = 1000
	if err := te.ArmFrom(strings.NewReader(`{}`)); err == nil {
		t.Error("want an error for a user")
	}
}

func TestStopHetzner(t *testing.T) {
	te := runningServer(t, "hetzner")
	created := testStart.Add(-100 * time.Minute)
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: created, ServerID: "42",
		Secrets: map[string]string{"token": fakeToken}})
	te.write("/home/robin/.config/salvo/hooks/stopping", "#!/bin/sh\n")
	os.Chmod(te.P("/home/robin/.config/salvo/hooks/stopping"), 0o755)

	var hook Cmd
	te.run.on("runuser", func(c Cmd) (Result, error) { hook = c; return Result{}, nil })
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "98765\n")
	var auth string
	deleted := false
	te.web.route("DELETE https://api.hetzner.cloud/v1/servers/98765", func(r *http.Request) (int, string) {
		// The volume must be free before the server goes.
		if te.volumeMounted() {
			t.Error("the delete came before the unmount")
		}
		auth = r.Header.Get("Authorization")
		deleted = true
		return 200, `{"action":{"id":1,"status":"running"}}`
	})

	if err := te.Stop(StopOptions{Reason: "idle 30 min"}); err != nil {
		t.Fatalf("Stop: %v\n%s", err, te.errOut.String())
	}
	if !deleted || auth != "Bearer "+fakeToken {
		t.Errorf("deleted = %v, auth ok = %v", deleted, auth == "Bearer "+fakeToken)
	}

	// The session record: 100 minutes are 2 paid hours.
	recs, err := te.readSessions()
	if err != nil || len(recs) != 1 {
		t.Fatalf("sessions = %+v, %v", recs, err)
	}
	r := recs[0]
	if r.Machine != "ci" || r.Provider != "hetzner" || r.Type != "cx23" || !r.Start.Equal(created) || !r.End.Equal(testStart) ||
		r.BilledSeconds != 7200 || r.Cost != 0.012 || r.Currency != "EUR" || r.Reason != "idle 30 min" {
		t.Errorf("record = %+v", r)
	}

	// The hook ran as the user with the facts of the session.
	if strings.Join(hook.Args, " ") != "-u robin -- /home/robin/.config/salvo/hooks/stopping" || hook.Timeout != 20*time.Second {
		t.Errorf("hook = %+v", hook)
	}
	env := strings.Join(hook.Env, "\n")
	for _, want := range []string{"SALVO_MACHINE=ci", "SALVO_REASON=idle 30 min", "SALVO_HOURS=2", "SALVO_COST=0.01", "SALVO_CURRENCY=EUR"} {
		if !strings.Contains(env, want) {
			t.Errorf("the hook did not get %s:\n%s", want, env)
		}
	}

	// The order of the shutdown.
	order := []string{
		"runuser -u robin",
		"loginctl terminate-user robin",
		"systemctl stop docker.socket docker.service containerd.service tailscaled.service",
		"pgrep -u robin",
		"pkill -KILL -u robin",
		"sync",
		"umount -R /var/lib/docker",
		"umount -R /var/lib/containerd",
		"umount -R /var/lib/tailscale",
		"umount /home",
	}
	pos := -1
	for _, want := range order {
		found := -1
		for i, c := range te.run.calls {
			if i > pos && strings.HasPrefix(c, want) {
				found = i
				break
			}
		}
		if found < 0 {
			t.Fatalf("%q is missing or out of order in:\n%s", want, strings.Join(te.run.calls, "\n"))
		}
		pos = found
	}
	if te.volumeMounted() {
		t.Error("/home is still mounted")
	}
	st, ok := te.loadStop()
	if !ok || st.Phase != phaseDeleting || st.Reason != "idle 30 min" {
		t.Errorf("stop state = %+v", st)
	}
	// No secret in anything that people read.
	for name, text := range map[string]string{"stdout": te.out.String(), "stderr": te.errOut.String(), "stop.json": te.read(stopFile), "calls": strings.Join(te.run.calls, "\n")} {
		if strings.Contains(text, fakeToken) {
			t.Errorf("the token is in %s", name)
		}
	}
}

func TestStopNoDelete(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: testStart.Add(-10 * time.Minute),
		Secrets: map[string]string{"token": fakeToken}})
	if err := te.Stop(StopOptions{Reason: "salvo down", NoDelete: true}); err != nil {
		t.Fatal(err)
	}
	if te.out.String() != "stopped\n" {
		t.Errorf("output = %q, want \"stopped\"", te.out.String())
	}
	if len(te.web.requests) != 0 {
		t.Errorf("--no-delete called the network: %q", te.web.requests)
	}
	if te.volumeMounted() {
		t.Error("/home is still mounted")
	}
	st := te.Status()
	if st.Idle.Active || st.Idle.StopAt != nil || !strings.Contains(st.Idle.Summary, "Stopped") || len(st.Problems) != 0 {
		t.Errorf("status after the stop = %+v, problems %q", st.Idle, st.Problems)
	}
	// The caller forgot the server. After a while that is a problem.
	te.clock.Add(15 * time.Minute)
	if st := te.Status(); len(st.Problems) != 1 || !strings.Contains(st.Problems[0], "still exists") {
		t.Errorf("problems = %q", st.Problems)
	}
	// A later stop without --no-delete only deletes: no second record, no
	// second shutdown.
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "7")
	te.web.text("DELETE https://api.hetzner.cloud/v1/servers/7", 200, "{}")
	calls := len(te.run.calls)
	if err := te.Stop(StopOptions{}); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if len(te.run.calls) != calls {
		t.Errorf("the second stop ran: %q", te.run.calls[calls:])
	}
}

func TestStopDeleteFails(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: testStart.Add(-10 * time.Minute),
		Secrets: map[string]string{"token": fakeToken}})
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "7")
	tries := 0
	te.web.route("DELETE https://api.hetzner.cloud/v1/servers/7", func(*http.Request) (int, string) {
		tries++
		return 503, `{"error":{"code":"service_error","message":"try again later"}}`
	})
	start := te.clock.Now()
	err := te.Stop(StopOptions{Reason: "idle 30 min"})
	if err == nil || !strings.Contains(err.Error(), "could not delete itself") || !strings.Contains(err.Error(), "keeps billing") {
		t.Fatalf("err = %v", err)
	}
	if tries != 4 {
		t.Errorf("tries = %d, want 4", tries)
	}
	if waited := te.clock.Now().Sub(start); waited < 50*time.Second {
		t.Errorf("waited only %v between the tries", waited)
	}
	st := te.Status()
	if len(st.Problems) != 1 || !strings.Contains(st.Problems[0], "could not delete itself") || !strings.Contains(st.Problems[0], "try again later") ||
		!strings.Contains(st.Problems[0], "salvo down ci") {
		t.Errorf("problems = %q", st.Problems)
	}
	if strings.Contains(strings.Join(st.Problems, " ")+err.Error(), fakeToken) {
		t.Error("the token is in a message")
	}

	// The watch loop tries again after 5 minutes, and this time it works.
	te.web.text("DELETE https://api.hetzner.cloud/v1/servers/7", 200, "{}")
	w := newWatcher(te.Env)
	stop, _ := te.loadStop()
	w.afterStop(stop, te.clock.Now().Add(time.Minute))
	if s, _ := te.loadStop(); s.Phase != phaseFailed {
		t.Errorf("retried too early: %+v", s)
	}
	w.afterStop(stop, te.clock.Now().Add(6*time.Minute))
	if s, _ := te.loadStop(); s.Phase != phaseDeleting || s.Error != "" {
		t.Errorf("after the retry: %+v", s)
	}
}

func TestStopWithoutToken(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.arm(agentapi.Arm{Type: "cx23", BillingUnit: "hour", Created: testStart.Add(-10 * time.Minute)})
	// `status` says so before it matters.
	if st := te.Status(); len(st.Problems) == 0 || !strings.Contains(strings.Join(st.Problems, " "), "no API token") {
		t.Errorf("problems = %q", st.Problems)
	}
	start := te.clock.Now()
	err := te.Stop(StopOptions{})
	if err == nil || !strings.Contains(err.Error(), "no Hetzner API token") {
		t.Fatalf("err = %v", err)
	}
	// A retry cannot make a token, so there is none.
	if te.clock.Now().Sub(start) > 10*time.Second {
		t.Error("retried a failure that cannot heal")
	}
}

func TestDeleteAzure(t *testing.T) {
	te := runningServer(t, "azure")
	const id = "/subscriptions/1111/resourceGroups/salvo/providers/Microsoft.Compute/virtualMachines/salvo-ci"
	te.web.route("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F", func(r *http.Request) (int, string) {
		if r.Header.Get("Metadata") != "true" {
			return 400, "no header"
		}
		return 200, `{"access_token":"AZ-TOKEN","expires_in":"3599","token_type":"Bearer"}`
	})
	te.web.text("GET http://169.254.169.254/metadata/instance/compute/resourceId?api-version=2021-02-01&format=text", 200, id)
	var auth string
	te.web.route("DELETE https://management.azure.com"+id+"?api-version="+azureComputeAPI+"&forceDeletion=true", func(r *http.Request) (int, string) {
		auth = r.Header.Get("Authorization")
		return 202, ""
	})
	m, _ := te.loadMachine()
	if err := te.deleteSelf(selfDelete{Machine: m}); err != nil {
		t.Fatalf("delete: %v (requests %q)", err, te.web.requests)
	}
	if auth != "Bearer AZ-TOKEN" {
		t.Errorf("auth = %q", auth)
	}

	// The server has no identity: a retry cannot help.
	te.web.text("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F", 400,
		`{"error":"invalid_request","error_description":"Identity not found"}`)
	err := te.deleteSelf(selfDelete{Machine: m})
	var fatal *fatalError
	if err == nil || !strings.Contains(err.Error(), "Identity not found") || !asFatal(err, &fatal) {
		t.Errorf("no identity: %v", err)
	}
	// The identity may not delete: also final, with the words of Azure.
	te.web.text("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F", 200, `{"access_token":"AZ-TOKEN"}`)
	te.web.text("DELETE https://management.azure.com"+id+"?api-version="+azureComputeAPI+"&forceDeletion=true", 403,
		`{"error":{"code":"AuthorizationFailed","message":"The client does not have authorization to perform action 'Microsoft.Compute/virtualMachines/delete'."}}`)
	err = te.deleteSelf(selfDelete{Machine: m})
	if err == nil || !strings.Contains(err.Error(), "does not have authorization") || !asFatal(err, &fatal) {
		t.Errorf("forbidden: %v", err)
	}
	// With a client ID from the CLI.
	te.web.text("GET http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&client_id=abc&resource=https%3A%2F%2Fmanagement.azure.com%2F", 200, `{"access_token":"T2"}`)
	te.web.text("DELETE https://management.azure.com"+id+"?api-version="+azureComputeAPI+"&forceDeletion=true", 204, "")
	if err := te.deleteSelf(selfDelete{Machine: m, Secrets: map[string]string{"client_id": "abc"}}); err != nil {
		t.Errorf("with a client ID: %v", err)
	}
}

func TestDeleteGCP(t *testing.T) {
	te := runningServer(t, "gcp")
	meta := func(path, body string) {
		te.web.route("GET http://metadata.google.internal/computeMetadata/v1"+path, func(r *http.Request) (int, string) {
			if r.Header.Get("Metadata-Flavor") != "Google" {
				return 403, "no header"
			}
			return 200, body
		})
	}
	meta("/instance/service-accounts/default/token", `{"access_token":"GCP-TOKEN","expires_in":3599,"token_type":"Bearer"}`)
	meta("/project/project-id", "my-project")
	meta("/instance/zone", "projects/123456/zones/europe-west4-a")
	meta("/instance/name", "salvo-ci")
	var auth string
	te.web.route("DELETE https://compute.googleapis.com/compute/v1/projects/my-project/zones/europe-west4-a/instances/salvo-ci", func(r *http.Request) (int, string) {
		auth = r.Header.Get("Authorization")
		return 200, `{"kind":"compute#operation","status":"RUNNING"}`
	})
	m, _ := te.loadMachine()
	if err := te.deleteSelf(selfDelete{Machine: m}); err != nil {
		t.Fatalf("delete: %v (requests %q)", err, te.web.requests)
	}
	if auth != "Bearer GCP-TOKEN" {
		t.Errorf("auth = %q", auth)
	}
	// The scope of the server does not allow the delete.
	te.web.text("DELETE https://compute.googleapis.com/compute/v1/projects/my-project/zones/europe-west4-a/instances/salvo-ci", 403,
		`{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED"}}`)
	err := te.deleteSelf(selfDelete{Machine: m})
	var fatal *fatalError
	if err == nil || !strings.Contains(err.Error(), "insufficient authentication scopes") || !asFatal(err, &fatal) {
		t.Errorf("forbidden: %v", err)
	}
	// A server that is gone already is a success.
	te.web.text("DELETE https://compute.googleapis.com/compute/v1/projects/my-project/zones/europe-west4-a/instances/salvo-ci", 404, `{"error":{"message":"not found"}}`)
	if err := te.deleteSelf(selfDelete{Machine: m}); err != nil {
		t.Errorf("gone already: %v", err)
	}
}

func TestDeleteUnknownCloud(t *testing.T) {
	te := runningServer(t, "")
	m, _ := te.loadMachine()
	if err := te.deleteSelf(selfDelete{Machine: m}); err == nil {
		t.Error("want an error")
	}
	m.Provider = "fake"
	if err := te.deleteSelf(selfDelete{Machine: m}); err == nil {
		t.Error("want an error")
	}
}

func asFatal(err error, target **fatalError) bool {
	f, ok := err.(*fatalError)
	if ok {
		*target = f
	}
	return ok
}

func TestSessionsFile(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.out.Reset()
	// No file yet: an empty JSON array, not null.
	if err := te.printSessions(true); err != nil || strings.TrimSpace(te.out.String()) != "[]" {
		t.Errorf("no sessions = %q, %v", te.out.String(), err)
	}
	for i := 0; i < 3; i++ {
		rec := agentapi.SessionRecord{Machine: "ci", Type: "cx23", Start: testStart.Add(time.Duration(i) * time.Hour), End: testStart.Add(time.Duration(i)*time.Hour + time.Minute),
			BilledSeconds: 3600, Hourly: 0.006, Cost: 0.006, Currency: "EUR", Reason: "idle 30 min"}
		if err := te.appendSession(rec); err != nil {
			t.Fatal(err)
		}
	}
	// A half line from a server that died is skipped.
	f, _ := os.OpenFile(te.P(agentapi.SessionsFile), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"machine":"ci","sta`)
	f.Close()
	te.out.Reset()
	if err := te.printSessions(true); err != nil {
		t.Fatal(err)
	}
	var recs []agentapi.SessionRecord
	if err := json.Unmarshal(te.out.Bytes(), &recs); err != nil || len(recs) != 3 || !recs[2].Start.Equal(testStart.Add(2*time.Hour)) {
		t.Errorf("sessions = %s (%v)", te.out.String(), err)
	}
	if fi, _ := os.Stat(te.P(agentapi.SessionsFile)); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of the session file = %v", fi.Mode().Perm())
	}
}
