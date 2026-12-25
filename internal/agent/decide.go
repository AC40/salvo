package agent

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const (
	unitHour   = "hour"
	unitSecond = "second"

	// With billing by the hour, an idle server is deleted only in the last
	// 9 minutes of a paid hour. Before that it costs nothing extra.
	hourWindow = 9 * time.Minute
	// The delete must be over before the next hour starts, so it does not
	// start in the last 2 minutes.
	hourMargin = 2 * time.Minute

	// defaultIdleMinutes is used when the machine config gives no idle time.
	defaultIdleMinutes = 30
	// unarmedProblemAfter is how long a server may wait for the Arm
	// document before `status` reports a problem.
	unarmedProblemAfter = 30 * time.Minute
	// unarmedLimit is how long an unarmed server may do nothing. Its start
	// was cut off, for example because the computer went to sleep, and the
	// person may never look again. A server that has its right to delete from
	// the cloud (Azure, Google Cloud) deletes itself then.
	unarmedLimit = 2 * time.Hour
)

// HoldState is a hold with what the agent found out about its process.
type HoldState struct {
	agentapi.Hold
	// Alive is true while the process of the hold runs.
	Alive bool
}

// DecideInput is everything the stop decision depends on. It holds no
// clock of its own: Now comes from the caller.
type DecideInput struct {
	Now    time.Time
	Booted time.Time
	// BootGrace is how long a fresh boot counts as activity.
	BootGrace time.Duration
	// Armed is false until the CLI sent the Arm document.
	Armed  bool
	Arm    agentapi.Arm
	Policy agentapi.IdlePolicy
	// KeepUntil is the time of `salvo keep`, or nil.
	KeepUntil *time.Time
	Holds     []HoldState
	// Observed are the reasons that the agent measured: ssh, agent, cpu,
	// custom.
	Observed []agentapi.Reason
	// LastActive is the last time a reason was seen before Now.
	LastActive time.Time
	// QuietSince and CanDelete are for a server that was never armed, because
	// its start was cut off. See unarmedLimit.
	QuietSince time.Time
	CanDelete  bool
	// Existing is true for a server that Salvo did not make. Salvo only
	// watches it: it is never armed and never stops.
	Existing bool
}

// Decision is the answer of Decide.
type Decision struct {
	Active  bool
	Reasons []agentapi.Reason
	// LastActive is Now for an active server, else the value from the input.
	LastActive  time.Time
	IdleSeconds int
	// QuietSince is when the last activity ended, not counting that the
	// server is unarmed. It is zero while something happens.
	QuietSince time.Time
	// Stop is true when the server must stop and delete itself now.
	Stop bool
	// StopReason goes into the session record: "idle 30 min", "max 8 h".
	StopReason string
	// StopAt is when the server deletes itself if it stays idle, or nil.
	StopAt  *time.Time
	Summary string
	// OpenHolds are the holds that count.
	OpenHolds []agentapi.Hold
}

// Decide says whether the server is busy, and whether it must stop now. It
// is a pure function: the same input gives the same answer.
func Decide(in DecideInput) Decision {
	now := in.Now
	var reasons []agentapi.Reason
	var d Decision

	if grace := in.BootGrace; grace > 0 && !in.Booted.IsZero() && now.Sub(in.Booted) < grace {
		reasons = append(reasons, agentapi.Reason{
			Kind:   agentapi.ReasonBoot,
			Detail: fmt.Sprintf("it started %s ago", minutes(now.Sub(in.Booted))),
		})
	}
	if in.KeepUntil != nil && in.KeepUntil.After(now) {
		reasons = append(reasons, agentapi.Reason{
			Kind:   agentapi.ReasonKeep,
			Detail: fmt.Sprintf("`salvo keep` holds it until %s", clock(*in.KeepUntil, now)),
		})
	}
	// The stop time, if the server went idle now, is not before the last
	// hold or keep ends.
	busyUntil := now
	if in.KeepUntil != nil && in.KeepUntil.After(busyUntil) {
		busyUntil = *in.KeepUntil
	}
	// The start period counts as activity until it is over, so the idle time
	// cannot begin before that.
	if grace := in.BootGrace; grace > 0 && !in.Booted.IsZero() {
		if end := in.Booted.Add(grace); end.After(busyUntil) {
			busyUntil = end
		}
	}
	for _, h := range in.Holds {
		if !h.Alive || (h.Expires != nil && !h.Expires.After(now)) {
			continue
		}
		d.OpenHolds = append(d.OpenHolds, h.Hold)
		what := h.Reason
		if what == "" {
			what = "a job"
		}
		reasons = append(reasons, agentapi.Reason{
			Kind:   agentapi.ReasonHold,
			Detail: fmt.Sprintf("a hold is open for %s", what),
		})
	}
	reasons = append(reasons, in.Observed...)
	if len(reasons) == 0 {
		d.QuietSince = in.QuietSince
		if d.QuietSince.IsZero() || d.QuietSince.After(now) {
			d.QuietSince = now
		}
	}
	if !in.Armed && !in.Existing {
		reasons = append(reasons, agentapi.Reason{
			Kind:   agentapi.ReasonUnarmed,
			Detail: "the Salvo CLI has not armed it yet, so it does not delete itself",
		})
	}

	d.Reasons = reasons
	d.Active = len(reasons) > 0
	d.LastActive = in.LastActive
	if d.Active || d.LastActive.IsZero() || d.LastActive.After(now) {
		d.LastActive = now
	}
	d.IdleSeconds = int(now.Sub(d.LastActive) / time.Second)

	idleFor := time.Duration(idleMinutes(in.Policy)) * time.Minute
	hourly := in.Arm.BillingUnit != unitSecond

	// The limit of max_hours counts even for a busy server.
	var maxAt *time.Time
	if in.Armed && in.Policy.MaxHours > 0 {
		t := maxHoursStop(in.Arm, in.Policy.MaxHours)
		maxAt = &t
	}

	// When the idle rule would stop the server.
	var idleAt *time.Time
	if in.Armed && !in.Policy.Never {
		due := d.LastActive.Add(idleFor)
		if d.Active {
			due = busyUntil.Add(idleFor)
		}
		if due.Before(now) {
			due = now
		}
		t := idleStop(in.Arm, due)
		idleAt = &t
	}

	switch {
	case in.Existing:
		// Salvo did not make this server, so it never stops it.
	case !in.Armed:
		// Do not stop before the price and the delete rights arrived, but do
		// not run for good either.
		if in.CanDelete && !in.Policy.Never && !d.QuietSince.IsZero() && now.Sub(d.QuietSince) >= max(unarmedLimit, idleFor) {
			d.Stop = true
			d.StopReason = "never armed"
		}
	case maxAt != nil && !now.Before(*maxAt):
		d.Stop = true
		d.StopReason = fmt.Sprintf("max %d h", in.Policy.MaxHours)
	case d.Active || in.Policy.Never:
	case d.IdleSeconds < int(idleFor/time.Second):
	case idleAt != nil && !now.Before(*idleAt):
		if !hourly || inHourWindow(in.Arm.Created, now) {
			d.Stop = true
			d.StopReason = fmt.Sprintf("idle %d min", d.IdleSeconds/60)
		}
	}

	d.StopAt = earliest(idleAt, maxAt)
	d.Summary = summary(in, d, idleAt, maxAt)
	return d
}

func idleMinutes(p agentapi.IdlePolicy) int {
	if p.Minutes <= 0 {
		return defaultIdleMinutes
	}
	return p.Minutes
}

// inHourWindow reports whether now is in minutes 51 to 58 of a paid hour.
// Paid hours count from the creation of the server.
func inHourWindow(created, now time.Time) bool {
	if now.Before(created) {
		return false
	}
	pos := now.Sub(created) % time.Hour
	return pos >= time.Hour-hourWindow && pos <= time.Hour-hourMargin
}

// idleStop returns the first moment at or after due at which an idle server
// may be deleted.
func idleStop(arm agentapi.Arm, due time.Time) time.Time {
	if arm.BillingUnit == unitSecond {
		// A delete before the least charged time saves nothing.
		if min := arm.Created.Add(time.Duration(arm.MinSeconds) * time.Second); arm.MinSeconds > 0 && due.Before(min) {
			return min
		}
		return due
	}
	if due.Before(arm.Created) {
		due = arm.Created
	}
	elapsed := due.Sub(arm.Created)
	hourStart := arm.Created.Add(elapsed - elapsed%time.Hour)
	pos := elapsed % time.Hour
	switch {
	case pos < time.Hour-hourWindow:
		return hourStart.Add(time.Hour - hourWindow)
	case pos <= time.Hour-hourMargin:
		return due
	}
	return hourStart.Add(2*time.Hour - hourWindow)
}

// maxHoursStop returns when the limit of max_hours stops the server. With
// billing by the hour that is the start of the delete window of the last
// allowed hour: a delete some seconds after the limit would start one more
// paid hour.
func maxHoursStop(arm agentapi.Arm, maxHours int) time.Time {
	limit := arm.Created.Add(time.Duration(maxHours) * time.Hour)
	if arm.BillingUnit == unitSecond {
		return limit
	}
	return limit.Add(-hourWindow)
}

func earliest(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case b.Before(*a):
		return b
	}
	return a
}

// reasonOrder is the order in which the summary names a reason.
var reasonOrder = map[string]int{
	agentapi.ReasonAgent:   0,
	agentapi.ReasonHold:    1,
	agentapi.ReasonKeep:    2,
	agentapi.ReasonSSH:     3,
	agentapi.ReasonCPU:     4,
	agentapi.ReasonCustom:  5,
	agentapi.ReasonBoot:    6,
	agentapi.ReasonUnarmed: 7,
}

// summary writes the one sentence that people read.
func summary(in DecideInput, d Decision, idleAt, maxAt *time.Time) string {
	now := in.Now
	limit := ""
	if maxAt != nil && (idleAt == nil || maxAt.Before(*idleAt) || d.Active) {
		limit = fmt.Sprintf(" Deletes itself at %s at the latest, because the limit of %d h ends then.", clock(*maxAt, now), in.Policy.MaxHours)
	}
	if d.Stop {
		return fmt.Sprintf("Stopping now (%s). The volume keeps all files.", d.StopReason)
	}
	if d.Active {
		rs := append([]agentapi.Reason{}, d.Reasons...)
		sort.SliceStable(rs, func(i, j int) bool { return reasonOrder[rs[i].Kind] < reasonOrder[rs[j].Kind] })
		first := rs[0]
		if first.Kind == agentapi.ReasonUnarmed {
			return "Not armed: " + first.Detail + "."
		}
		// "Claude Code is working, and 1 more activity." The folders and the
		// other activities are in the list below the sentence.
		s := first.Short
		if s == "" {
			s = first.Detail
		}
		s = upperFirst(s)
		more := 0
		for _, r := range rs[1:] {
			if r.Kind != agentapi.ReasonUnarmed {
				more++
			}
		}
		switch {
		case more == 1:
			s += ", and 1 more activity"
		case more > 1:
			s += fmt.Sprintf(", and %d more activities", more)
		}
		s += "."
		if !in.Armed && !in.Existing {
			s += " Not armed yet, so it does not delete itself."
		}
		return s + limit
	}
	idle := "Idle for " + minutes(time.Duration(d.IdleSeconds)*time.Second) + "."
	if in.Existing {
		return idle + " Salvo watches this server and never stops it."
	}
	if in.Policy.Never {
		return idle + " The idle rule is off, so only `salvo down` stops this server." + limit
	}
	if idleAt == nil {
		return idle + limit
	}
	if limit != "" {
		return idle + limit
	}
	when := "Deletes itself at " + clock(*idleAt, now)
	if !idleAt.After(now.Add(time.Minute)) {
		when = "Deletes itself within a minute"
	}
	return idle + " " + when + " if it stays idle."
}

// upperFirst starts a sentence with a capital letter.
func upperFirst(s string) string {
	for i, r := range s {
		return strings.ToUpper(string(r)) + s[i+len(string(r)):]
	}
	return s
}

// minutes writes a duration as people say it.
func minutes(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "less than 1 min"
	case m < 120:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// clock writes a time of day in the zone of the server. It adds the date
// when the day differs from today.
func clock(t, now time.Time) string {
	t = t.In(now.Location())
	s := t.Format("15:04")
	if t.YearDay() != now.YearDay() || t.Year() != now.Year() {
		s = t.Format("Jan 2 15:04")
	}
	if zone, _ := t.Zone(); zone == "UTC" {
		s += " UTC"
	}
	return s
}

// billedSeconds returns the charged time of a server that ran for the given
// time: rounded up to the billing unit, and not less than the minimum.
func billedSeconds(arm agentapi.Arm, ran time.Duration) int {
	if ran < 0 {
		ran = 0
	}
	secs := int(math.Ceil(ran.Seconds()))
	if arm.BillingUnit == unitSecond {
		if secs < arm.MinSeconds {
			secs = arm.MinSeconds
		}
		return secs
	}
	hours := (secs + 3599) / 3600
	if hours < 1 {
		hours = 1
	}
	return hours * 3600
}

// cost is billed hours times the price of one hour, rounded to 4 places.
func cost(billed int, hourly float64) float64 {
	return math.Round(float64(billed)/3600*hourly*10000) / 10000
}

// billing fills the cost of the running session.
func billing(arm agentapi.Arm, armed bool, now time.Time) agentapi.Billing {
	if !armed {
		return agentapi.Billing{}
	}
	billed := billedSeconds(arm, now.Sub(arm.Created))
	b := agentapi.Billing{
		Hourly:   arm.Hourly,
		Currency: arm.Currency,
		Unit:     arm.BillingUnit,
		Cost:     cost(billed, arm.Hourly),
	}
	if arm.BillingUnit != unitSecond {
		until := arm.Created.Add(time.Duration(billed) * time.Second)
		b.PaidUntil = &until
	}
	return b
}

// money writes a price with its currency sign, as the Salvo CLI does:
// "€ 0.03", "$0.03", "0.03 CHF".
func money(amount float64, currency string, digits int) string {
	sign := map[string]string{"EUR": "€ ", "USD": "$", "GBP": "£"}[currency]
	if sign == "" {
		return strings.TrimSpace(fmt.Sprintf("%.*f %s", digits, amount, currency))
	}
	return fmt.Sprintf("%s%.*f", sign, digits, amount)
}

// shortHome writes a path below the user's home with a tilde.
func shortHome(path, home string) string {
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + path[len(home):]
	}
	return path
}
