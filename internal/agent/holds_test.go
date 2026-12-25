package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// procStat is a line of /proc/<pid>/stat with the given state and start time.
func procStat(pid int, name, state string, start int64) string {
	return fmt.Sprintf("%d (%s) %s 1 1 1 0 -1 4194304 100 0 0 0 1 1 0 0 20 0 1 0 %d 1000000 100 18446744073709551615\n", pid, name, state, start)
}

func TestHoldBookkeeping(t *testing.T) {
	te := newTestEnv(t)
	te.euid = 1000
	if err := te.makeRunDirs(); err != nil {
		t.Fatal(err)
	}
	// The command is alive while Hold waits for it.
	var during []HoldState
	te.Start = func(argv []string) (Process, error) {
		te.write("/proc/4242/stat", procStat(4242, "npm test", "S", 5555))
		return &fakeProc{pid: 4242, code: 3, hook: func() {
			during = te.readHolds()
			os.RemoveAll(te.P("/proc/4242"))
		}}, nil
	}
	code, err := te.Hold("", 0, []string{"/usr/bin/npm", "test"})
	if err != nil || code != 3 {
		t.Fatalf("Hold = %d, %v; want the status of the command", code, err)
	}
	if len(during) != 1 {
		t.Fatalf("holds while the command ran = %+v", during)
	}
	h := during[0]
	if !h.Alive || h.PID != 4242 || h.Reason != "npm" || h.ID == "" || !h.Since.Equal(testStart) || h.Expires != nil {
		t.Errorf("hold = %+v", h)
	}
	// The file is gone when the command ended.
	if after := te.readHolds(); len(after) != 0 {
		t.Errorf("holds after the command = %+v", after)
	}

	// With a reason and a limit.
	te.Start = func(argv []string) (Process, error) {
		te.write("/proc/4243/stat", procStat(4243, "make", "R", 6000))
		return &fakeProc{pid: 4243, hook: func() { during = te.readHolds() }}, nil
	}
	if code, err := te.Hold("the nightly build", 2*time.Hour, []string{"make"}); err != nil || code != 0 {
		t.Fatalf("Hold = %d, %v", code, err)
	}
	if len(during) != 1 || during[0].Reason != "the nightly build" || during[0].Expires == nil || !during[0].Expires.Equal(testStart.Add(2*time.Hour)) {
		t.Errorf("hold with a limit = %+v", during)
	}

	// No command, and a command that does not start.
	if code, err := te.Hold("", 0, nil); err == nil || code != 2 {
		t.Errorf("no command = %d, %v", code, err)
	}
	te.Start = func([]string) (Process, error) { return nil, errors.New("not found") }
	if code, err := te.Hold("", 0, []string{"nope"}); err == nil || code != 127 {
		t.Errorf("bad command = %d, %v", code, err)
	}
	if left := te.readHolds(); len(left) != 0 {
		t.Errorf("a failed start left a hold: %+v", left)
	}
}

func TestHoldLiveness(t *testing.T) {
	te := newTestEnv(t)
	if err := te.makeRunDirs(); err != nil {
		t.Fatal(err)
	}
	put := func(id string, pid int, ticks int64, since time.Time, expires *time.Time) {
		b, _ := json.Marshal(holdFile{Hold: agentapi.Hold{ID: id, Reason: id, PID: pid, Since: since, Expires: expires}, StartTicks: ticks})
		te.write(holdPath(id), string(b))
	}
	now := te.clock.Now()
	past := now.Add(-time.Minute)
	// alive
	te.write("/proc/100/stat", procStat(100, "sleep", "S", 111))
	put("alive", 100, 111, now.Add(-3*time.Hour), nil)
	// the process is gone
	put("dead", 200, 222, now.Add(-2*time.Hour), nil)
	// another process got the same number later
	te.write("/proc/300/stat", procStat(300, "other (x) y", "S", 999))
	put("reused", 300, 333, now.Add(-time.Hour), nil)
	// ended, and its parent has not collected it yet
	te.write("/proc/400/stat", procStat(400, "zombie", "Z", 444))
	put("zombie", 400, 444, now.Add(-30*time.Minute), nil)
	// alive, but past its limit
	te.write("/proc/500/stat", procStat(500, "long", "S", 555))
	put("expired", 500, 555, now.Add(-20*time.Minute), &past)
	// not a hold file
	te.write(agentapi.HoldsDir+"/junk.json", "{not json")
	te.write(agentapi.HoldsDir+"/readme.txt", "x")

	holds := te.readHolds()
	alive := map[string]bool{}
	var order []string
	for _, h := range holds {
		alive[h.ID] = h.Alive
		order = append(order, h.ID)
	}
	if strings.Join(order, ",") != "alive,dead,reused,zombie,expired" {
		t.Errorf("order = %v, want oldest first", order)
	}
	want := map[string]bool{"alive": true, "dead": false, "reused": false, "zombie": false, "expired": true}
	for id, w := range want {
		if alive[id] != w {
			t.Errorf("hold %s alive = %v, want %v", id, alive[id], w)
		}
	}

	// Only the live hold inside its limit keeps the server up.
	d := Decide(DecideInput{Now: now, Booted: now.Add(-5 * time.Hour), Armed: true,
		Arm: agentapi.Arm{BillingUnit: "second", Created: now.Add(-5 * time.Hour)}, Holds: holds, LastActive: now.Add(-4 * time.Hour)})
	if !d.Active || len(d.OpenHolds) != 1 || d.OpenHolds[0].ID != "alive" {
		t.Errorf("decision = %+v", d)
	}

	// The watch loop removes the files of holds that are over.
	te.cleanHolds(holds)
	left := te.readHolds()
	if len(left) != 1 || left[0].ID != "alive" {
		t.Errorf("after the clean-up = %+v", left)
	}

	// `hold ls`
	if err := te.printHolds(false); err != nil {
		t.Fatal(err)
	}
	if out := te.out.String(); !strings.Contains(out, "alive") || !strings.Contains(out, "pid 100") || strings.Contains(out, "dead") {
		t.Errorf("hold ls:\n%s", out)
	}
	te.out.Reset()
	if err := te.printHolds(true); err != nil {
		t.Fatal(err)
	}
	var listed []agentapi.Hold
	if err := json.Unmarshal(te.out.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].ID != "alive" {
		t.Errorf("hold ls --json = %s (%v)", te.out.String(), err)
	}
}

func TestKeep(t *testing.T) {
	te := newTestEnv(t)
	te.euid = 1000 // the machine's user, without sudo
	if err := te.Keep("2h"); err == nil {
		t.Error("want an error on a server that is not ready")
	}
	if err := te.makeRunDirs(); err != nil {
		t.Fatal(err)
	}
	te.mount("/dev/sdb", "/home")
	if err := te.Keep("2h"); err != nil {
		t.Fatal(err)
	}
	until := te.keepUntil()
	if until == nil || !until.Equal(testStart.Add(2*time.Hour)) {
		t.Fatalf("keepUntil = %v", until)
	}
	if !strings.Contains(te.out.String(), "No auto-stop until 14:00 UTC") {
		t.Errorf("output = %q", te.out.String())
	}
	// The user cannot write to the volume's state folder. The watch loop
	// copies the time there.
	if te.exists(agentapi.KeepFile) {
		t.Error("the user wrote the copy on the volume")
	}
	te.euid = 0
	te.syncKeep()
	if got := strings.TrimSpace(te.read(agentapi.KeepFile)); got != "2026-12-16T14:00:00Z" {
		t.Errorf("copy on the volume = %q", got)
	}

	// A new server: /run is empty, prepare brings the time back.
	os.Remove(te.P(runKeepFile))
	if te.keepUntil() != nil {
		t.Fatal("keep still set")
	}
	te.restoreKeep()
	if u := te.keepUntil(); u == nil || !u.Equal(testStart.Add(2*time.Hour)) {
		t.Errorf("restored keep = %v", u)
	}

	// A keep time that is over counts as off, and the copy goes away.
	te.clock.Add(3 * time.Hour)
	if te.keepUntil() != nil {
		t.Error("a keep time in the past still counts")
	}
	te.syncKeep()
	if te.exists(agentapi.KeepFile) {
		t.Error("the copy of an old keep time is still there")
	}

	// off
	if err := te.Keep("1d"); err != nil {
		t.Fatal(err)
	}
	if !te.exists(agentapi.KeepFile) {
		t.Error("root did not write the copy on the volume")
	}
	if err := te.Keep("off"); err != nil {
		t.Fatal(err)
	}
	if te.keepUntil() != nil || te.exists(agentapi.KeepFile) || te.exists(runKeepFile) {
		t.Error("keep off left a time")
	}
	if err := te.Keep("off"); err != nil {
		t.Errorf("keep off twice: %v", err)
	}
	if err := te.Keep("soon"); err == nil {
		t.Error("want an error for a bad time span")
	}
	// The old format, unix seconds, still reads.
	if u := parseKeepTime("1797422400\n"); u == nil || u.Unix() != 1797422400 {
		t.Errorf("unix seconds = %v", u)
	}
	if parseKeepTime("") != nil || parseKeepTime("garbage") != nil {
		t.Error("garbage must be off")
	}
}
