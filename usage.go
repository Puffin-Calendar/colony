package main

import (
	"regexp"
	"strconv"
	"sync"
	"time"
	_ "time/tzdata" // a small Linux has no time zones of its own
)

type Usage struct {
	Five      float64   `json:"five"` // percent left of the five hours
	Week      float64   `json:"week"` // percent left of the week
	FiveReset time.Time `json:"five_reset"`
	WeekReset time.Time `json:"week_reset"`
	Read      time.Time `json:"read"`    // zero when it is not signed in
	Asked     time.Time `json:"asked"`   // the last try, which may have failed
	Refused   time.Time `json:"refused"` // it takes no work until then
	SignInEnd time.Time `json:"signin_end"`
}

var margin = time.Minute // a limit ends by the clock of somebody else

var line = regexp.MustCompile(`(?m)^Current (session|week \(all models\)): (\d+)% used(?:.*resets (.+?) \((.+?)\))?`)

// usage understands the text of `claude -p /usage`.
func usage(text string, now time.Time) (u Usage, ok bool) {
	found := 0
	for _, m := range line.FindAllStringSubmatch(text, -1) {
		used, _ := strconv.ParseFloat(m[2], 64)
		if at := when(m[3], m[4], now); m[1] == "session" {
			u.Five, u.FiveReset = 100-used, at
		} else {
			u.Week, u.WeekReset = 100-used, at
		}
		found++
	}
	u.Read = now
	return u, found == 2
}

// when reads "Dec 24 at 9:50pm" in the time zone that stands behind it. The text names the year only when it is another
// one than now: "Jan 2, 2027 at 2am".
func when(s, zone string, now time.Time) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.Local
	}
	for _, f := range []string{"Jan 2 at 3:04pm", "Jan 2 at 3pm", "Jan 2, 2006 at 3:04pm", "Jan 2, 2006 at 3pm"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			if t.Year() > 0 {
				return t
			}
			t = t.AddDate(now.In(loc).Year(), 0, 0)
			if t.Before(now.AddDate(0, -6, 0)) {
				t = t.AddDate(1, 0, 0)
			}
			return t
		}
	}
	return time.Time{}
}

// logins gives the accounts Colony may use, with numbers no older than max. New ones come from Claude Code itself.
func logins(max time.Duration) (ls []Login) {
	locked(func() {
		ls = accounts()
		known := map[string]Usage{}
		load("usage.json", &known)
		var wait sync.WaitGroup
		for i := range ls {
			ls[i].Usage = known[ls[i].ID]
			if time.Since(ls[i].Asked) >= max {
				wait.Go(ls[i].refresh)
			}
		}
		wait.Wait()
		for _, l := range ls {
			known[l.ID] = l.Usage
		}
		save("usage.json", known)
	})
	return ls
}

// latest is an account with its numbers from now. What it keeps stays as the task has it, which may use more.
func (l Login) latest(max time.Duration) Login {
	for _, x := range logins(max) {
		if x.ID == l.ID {
			x.Keep = l.Keep
			return x
		}
	}
	return l
}

func (l *Login) refresh() {
	me := l.status()
	u, ok := usage(string(l.ask("-p", "/usage")), time.Now())
	if !ok { // offline or slow for a moment: the old numbers are better than none
		u = l.Usage
	}
	if me.LoggedIn != nil && !*me.LoggedIn {
		u.Read = time.Time{}
	}
	u.Asked, u.Refused, u.SignInEnd = time.Now(), l.Refused, me.LoginExpiresAt
	l.Usage = u
}

func (l Login) refuse(until time.Time) {
	known := map[string]Usage{}
	change("usage.json", &known, func() {
		u := known[l.ID]
		u.Refused = until.Add(margin)
		known[l.ID] = u
	})
}

// note keeps the numbers that a task hears while it works.
func (l Login) note(now Usage) {
	known := map[string]Usage{}
	change("usage.json", &known, func() {
		u := known[l.ID]
		u.Five, u.Week, u.FiveReset, u.WeekReset, u.Read = now.Five, now.Week, now.FiveReset, now.WeekReset, now.Read
		known[l.ID] = u
	})
}
