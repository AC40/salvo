package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

func ptr(t time.Time) *time.Time { return &t }

func TestDecide(t *testing.T) {
	created := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return created.Add(time.Duration(min) * time.Minute) }
	hourArm := agentapi.Arm{BillingUnit: "hour", Hourly: 0.03, Currency: "EUR", Created: created}
	secArm := agentapi.Arm{BillingUnit: "second", Hourly: 0.2, Currency: "USD", Created: created}
	idle30 := agentapi.IdlePolicy{Minutes: 30}
	cpu := []agentapi.Reason{{Kind: agentapi.ReasonCPU, Detail: "the processors are 40 % busy"}}

	tests := []struct {
		name string
		in   DecideInput
		// want
		stop       bool
		active     bool
		reason     string     // stop reason
		kinds      string     // reason kinds, comma separated
		stopAt     *time.Time // nil means: do not check
		noStopAt   bool
		inSummary  string
		lastActive *time.Time
	}{
		{
			name:   "unarmed never stops, however idle",
			in:     DecideInput{Now: at(300), Booted: created, BootGrace: 10 * time.Minute, Policy: idle30, LastActive: at(20)},
			active: true, kinds: "unarmed", noStopAt: true, inSummary: "Not armed",
		},
		{
			name:   "boot grace keeps a fresh server",
			in:     DecideInput{Now: at(5), Booted: at(1), BootGrace: 10 * time.Minute, Armed: true, Arm: secArm, Policy: idle30, LastActive: at(1)},
			active: true, kinds: "boot", inSummary: "It started 4 min ago",
		},
		{
			name: "boot grace is over after 10 minutes",
			in:   DecideInput{Now: at(12), Booted: at(1), BootGrace: 10 * time.Minute, Armed: true, Arm: secArm, Policy: idle30, LastActive: at(11)},
			// idle for 1 minute, due at minute 41
			stopAt: ptr(at(41)), inSummary: "Idle for 1 min. Deletes itself at 10:41 UTC if it stays idle.",
		},
		{
			name: "hourly: idle long enough but early in the paid hour waits",
			in:   DecideInput{Now: at(40), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5)},
			stop: false, stopAt: ptr(at(51)), inSummary: "Deletes itself at 10:51 UTC if it stays idle.",
		},
		{
			name: "hourly: minute 50:59 is still too early",
			in:   DecideInput{Now: created.Add(50*time.Minute + 59*time.Second), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5)},
			stop: false, stopAt: ptr(at(51)),
		},
		{
			name: "hourly: minute 51 deletes",
			in:   DecideInput{Now: at(51), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5)},
			stop: true, reason: "idle 46 min",
		},
		{
			name: "hourly: minute 58 still deletes",
			in:   DecideInput{Now: at(58), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5)},
			stop: true, reason: "idle 53 min",
		},
		{
			name: "hourly: after minute 58 it is too late, wait for the next hour",
			in:   DecideInput{Now: created.Add(58*time.Minute + 30*time.Second), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5)},
			stop: false, stopAt: ptr(at(111)),
		},
		{
			name: "hourly: in the window but not idle long enough",
			in:   DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(40)},
			// due at 70, which is in the second hour: its window opens at 111
			stop: false, stopAt: ptr(at(111)),
		},
		{
			name: "hourly: the idle time ends inside the window",
			in:   DecideInput{Now: at(40), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(25)},
			stop: false, stopAt: ptr(at(55)),
		},
		{
			name: "hourly: paid hours count from the creation, not from the boot",
			in:   DecideInput{Now: at(60 + 52), Booted: at(30), Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(60)},
			stop: true, reason: "idle 52 min",
		},
		{
			name: "per second: deletes as soon as the idle time is over",
			in:   DecideInput{Now: at(35), Booted: created, Armed: true, Arm: secArm, Policy: idle30, LastActive: at(5)},
			stop: true, reason: "idle 30 min",
		},
		{
			name: "per second: one minute before the idle time is over",
			in:   DecideInput{Now: at(34), Booted: created, Armed: true, Arm: secArm, Policy: idle30, LastActive: at(5)},
			stop: false, stopAt: ptr(at(35)),
		},
		{
			name: "per second: not before the least charged time",
			in: DecideInput{Now: at(3), Booted: created, Armed: true,
				Arm:    agentapi.Arm{BillingUnit: "second", Created: created, MinSeconds: 600},
				Policy: agentapi.IdlePolicy{Minutes: 1}, LastActive: at(1)},
			stop: false, stopAt: ptr(at(10)),
		},
		{
			name:   "keep holds the server",
			in:     DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5), KeepUntil: ptr(at(120))},
			active: true, kinds: "keep", inSummary: "`salvo keep` holds it until 12:00 UTC",
			// idle from 12:00 on: due 12:30, window of the third hour opens 12:51
			stopAt: ptr(at(171)), lastActive: ptr(at(55)),
		},
		{
			name: "a keep time that is over does nothing",
			in:   DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5), KeepUntil: ptr(at(50))},
			stop: true, reason: "idle 50 min",
		},
		{
			name: "a hold with a live process holds the server",
			in: DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5),
				Holds: []HoldState{{Hold: agentapi.Hold{ID: "a1", Reason: "the nightly build", PID: 7}, Alive: true}}},
			active: true, kinds: "hold", inSummary: "A hold is open for the nightly build.",
		},
		{
			name: "a hold with a dead process does not count",
			in: DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5),
				Holds: []HoldState{{Hold: agentapi.Hold{ID: "a1", Reason: "build", PID: 7}, Alive: false}}},
			stop: true, reason: "idle 50 min",
		},
		{
			name: "a hold that is past its limit does not count",
			in: DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5),
				Holds: []HoldState{{Hold: agentapi.Hold{ID: "a1", Reason: "build", PID: 7, Expires: ptr(at(50))}, Alive: true}}},
			stop: true, reason: "idle 50 min",
		},
		{
			name:   "measured activity keeps the server and moves last-active",
			in:     DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30, LastActive: at(5), Observed: cpu},
			active: true, kinds: "cpu", lastActive: ptr(at(55)),
		},
		{
			name: "policy never: only salvo down stops the server",
			in:   DecideInput{Now: at(55 + 600), Booted: created, Armed: true, Arm: hourArm, Policy: agentapi.IdlePolicy{Never: true}, LastActive: at(5)},
			stop: false, noStopAt: true, inSummary: "only `salvo down` stops this server",
		},
		{
			name: "max_hours stops a busy server, per second",
			in:   DecideInput{Now: at(8 * 60), Booted: created, Armed: true, Arm: secArm, Policy: agentapi.IdlePolicy{Minutes: 30, MaxHours: 8}, LastActive: at(5), Observed: cpu},
			stop: true, reason: "max 8 h", active: true, kinds: "cpu",
		},
		{
			name: "max_hours: one minute before the limit a busy server runs on",
			in:   DecideInput{Now: at(8*60 - 1), Booted: created, Armed: true, Arm: secArm, Policy: agentapi.IdlePolicy{Minutes: 30, MaxHours: 8}, LastActive: at(5), Observed: cpu},
			stop: false, active: true, kinds: "cpu", stopAt: ptr(at(8 * 60)), inSummary: "at the latest",
		},
		{
			name: "max_hours with hourly billing stops in the window of the last paid hour",
			in:   DecideInput{Now: at(8*60 - 9), Booted: created, Armed: true, Arm: hourArm, Policy: agentapi.IdlePolicy{Minutes: 30, MaxHours: 8}, LastActive: at(5), Observed: cpu},
			stop: true, reason: "max 8 h", active: true, kinds: "cpu",
		},
		{
			name: "max_hours with hourly billing: before the window a busy server runs on",
			in:   DecideInput{Now: at(8*60 - 10), Booted: created, Armed: true, Arm: hourArm, Policy: agentapi.IdlePolicy{Minutes: 30, MaxHours: 8}, LastActive: at(5), Observed: cpu},
			stop: false, active: true, kinds: "cpu", stopAt: ptr(at(8*60 - 9)),
		},
		{
			name: "max_hours also limits a machine with the policy never",
			in:   DecideInput{Now: at(2 * 60), Booted: created, Armed: true, Arm: secArm, Policy: agentapi.IdlePolicy{Never: true, MaxHours: 2}, LastActive: at(5)},
			stop: true, reason: "max 2 h",
		},
		{
			name: "max_hours does not stop an unarmed server",
			in:   DecideInput{Now: at(9 * 60), Booted: created, Policy: agentapi.IdlePolicy{Minutes: 30, MaxHours: 8}, LastActive: at(5)},
			stop: false, active: true, kinds: "unarmed", noStopAt: true,
		},
		{
			name: "no idle minutes in the config means 30",
			in:   DecideInput{Now: at(29), Booted: created, Armed: true, Arm: secArm, LastActive: created},
			stop: false, stopAt: ptr(at(30)),
		},
		{
			name: "a server that was never seen active counts as active now",
			in:   DecideInput{Now: at(55), Booted: created, Armed: true, Arm: hourArm, Policy: idle30},
			stop: false, lastActive: ptr(at(55)),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.in)
			if d.Stop != tc.stop {
				t.Errorf("Stop = %v, want %v (summary: %s)", d.Stop, tc.stop, d.Summary)
			}
			if d.Active != tc.active {
				t.Errorf("Active = %v, want %v", d.Active, tc.active)
			}
			if tc.stop && d.StopReason != tc.reason {
				t.Errorf("StopReason = %q, want %q", d.StopReason, tc.reason)
			}
			var kinds []string
			for _, r := range d.Reasons {
				kinds = append(kinds, r.Kind)
			}
			if got := strings.Join(kinds, ","); got != tc.kinds {
				t.Errorf("reasons = %q, want %q", got, tc.kinds)
			}
			if tc.stopAt != nil && (d.StopAt == nil || !d.StopAt.Equal(*tc.stopAt)) {
				t.Errorf("StopAt = %v, want %v", d.StopAt, tc.stopAt)
			}
			if tc.noStopAt && d.StopAt != nil {
				t.Errorf("StopAt = %v, want none", d.StopAt)
			}
			if tc.inSummary != "" && !strings.Contains(d.Summary, tc.inSummary) {
				t.Errorf("Summary = %q, want it to contain %q", d.Summary, tc.inSummary)
			}
			if tc.lastActive != nil && !d.LastActive.Equal(*tc.lastActive) {
				t.Errorf("LastActive = %v, want %v", d.LastActive, tc.lastActive)
			}
			if d.Summary == "" || !strings.HasSuffix(d.Summary, ".") {
				t.Errorf("Summary %q is not a sentence", d.Summary)
			}
			if d.Active != (len(d.Reasons) > 0) {
				t.Errorf("Active = %v with %d reasons", d.Active, len(d.Reasons))
			}
		})
	}
}

// A stop that Decide plans must come true: when the clock reaches StopAt and
// nothing happened, Decide says stop.
func TestDecideStopAtComesTrue(t *testing.T) {
	created := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	for _, unit := range []string{"hour", "second"} {
		for idleMin := 1; idleMin <= 180; idleMin += 7 {
			for lastMin := 0; lastMin < 240; lastMin += 11 {
				in := DecideInput{
					Booted: created, Armed: true,
					Arm:        agentapi.Arm{BillingUnit: unit, Created: created},
					Policy:     agentapi.IdlePolicy{Minutes: idleMin},
					LastActive: created.Add(time.Duration(lastMin) * time.Minute),
				}
				in.Now = in.LastActive.Add(time.Minute)
				d := Decide(in)
				if d.Stop {
					continue
				}
				if d.StopAt == nil {
					t.Fatalf("%s idle=%d last=%d: no StopAt", unit, idleMin, lastMin)
				}
				in.Now = d.StopAt.Add(-time.Second)
				if Decide(in).Stop {
					t.Errorf("%s idle=%d last=%d: stops one second before StopAt", unit, idleMin, lastMin)
				}
				in.Now = *d.StopAt
				d2 := Decide(in)
				if !d2.Stop {
					t.Errorf("%s idle=%d last=%d: no stop at StopAt %v (%s)", unit, idleMin, lastMin, d.StopAt, d2.Summary)
				}
				if unit == "hour" {
					pos := in.Now.Sub(created) % time.Hour
					if pos < 51*time.Minute || pos > 58*time.Minute {
						t.Errorf("hour idle=%d last=%d: stop at minute %v of the paid hour", idleMin, lastMin, pos)
					}
				}
			}
		}
	}
}

func TestBilling(t *testing.T) {
	created := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	hour := agentapi.Arm{BillingUnit: "hour", Hourly: 0.112, Currency: "EUR", Created: created}
	sec := agentapi.Arm{BillingUnit: "second", Hourly: 0.36, Currency: "USD", Created: created}
	secMin := agentapi.Arm{BillingUnit: "second", Hourly: 0.36, Created: created, MinSeconds: 60}
	tests := []struct {
		arm    agentapi.Arm
		ran    time.Duration
		billed int
		cost   float64
	}{
		{hour, 0, 3600, 0.112},
		{hour, time.Second, 3600, 0.112},
		{hour, time.Hour, 3600, 0.112},
		{hour, time.Hour + time.Second, 7200, 0.224},
		{hour, 5*time.Hour + 59*time.Minute, 6 * 3600, 0.672},
		{sec, 0, 0, 0},
		{sec, 1500 * time.Millisecond, 2, 0.0002},
		{sec, 30 * time.Minute, 1800, 0.18},
		{secMin, 10 * time.Second, 60, 0.006},
		{secMin, 2 * time.Minute, 120, 0.012},
		{hour, -time.Minute, 3600, 0.112},
	}
	for _, tc := range tests {
		got := billedSeconds(tc.arm, tc.ran)
		if got != tc.billed {
			t.Errorf("billedSeconds(%s, %v) = %d, want %d", tc.arm.BillingUnit, tc.ran, got, tc.billed)
		}
		if c := cost(got, tc.arm.Hourly); c != tc.cost {
			t.Errorf("cost(%s, %v) = %v, want %v", tc.arm.BillingUnit, tc.ran, c, tc.cost)
		}
	}

	b := billing(hour, true, created.Add(90*time.Minute))
	if b.Cost != 0.224 || b.PaidUntil == nil || !b.PaidUntil.Equal(created.Add(2*time.Hour)) || b.Unit != "hour" || b.Currency != "EUR" {
		t.Errorf("billing by the hour = %+v", b)
	}
	b = billing(sec, true, created.Add(90*time.Minute))
	if b.Cost != 0.54 || b.PaidUntil != nil {
		t.Errorf("billing by the second = %+v", b)
	}
	if b := billing(hour, false, created); b != (agentapi.Billing{}) {
		t.Errorf("billing of an unarmed server = %+v, want nothing", b)
	}

	m := &agentapi.Machine{Name: "ci", Provider: "hetzner"}
	rec := sessionRecord(m, hour, true, created.Add(time.Minute), created.Add(100*time.Minute), "idle 30 min")
	if !rec.Start.Equal(created) || rec.BilledSeconds != 7200 || rec.Cost != 0.224 || rec.Reason != "idle 30 min" || rec.Machine != "ci" || rec.Currency != "EUR" {
		t.Errorf("session record = %+v", rec)
	}
	if hoursText(7200) != "2" || hoursText(900) != "0.25" {
		t.Errorf("hoursText = %q, %q", hoursText(7200), hoursText(900))
	}
}
