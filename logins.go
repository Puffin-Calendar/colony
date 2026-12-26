package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // a small Linux has no time zones of its own
)

// Login is one Claude Code sign-in: a folder that CLAUDE_CONFIG_DIR points to. The usual one, ~/.claude, has no Dir.
type Login struct {
	Name  string `json:"name"`
	Dir   string `json:"dir,omitempty"`
	Usage `json:"-"`
}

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

const keep = 10 // percent of each window that stays free for the person

// folders finds what may be a login on this computer: ~/.claude and ~/.claude-*.
func folders() []Login {
	u, _ := os.UserHomeDir()
	all := []Login{{Name: "main"}}
	dirs, _ := filepath.Glob(filepath.Join(u, ".claude-*"))
	for _, d := range dirs {
		// Claude Code keeps lock folders next to its own, such as ~/.claude-work.lock.
		if i, err := os.Stat(d); err == nil && i.IsDir() && !strings.HasSuffix(d, ".lock") {
			all = append(all, Login{Name: strings.TrimPrefix(filepath.Base(d), ".claude-"), Dir: d})
		}
	}
	return all
}

// env is the environment for a Claude Code on this login: without what belongs to a session around us, and without
// keys that would bill an API account instead of the plan.
func (l Login) env(extra ...string) []string {
	var out []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CLAUDE") && !strings.HasPrefix(e, "ANTHROPIC_") {
			out = append(out, e)
		}
	}
	if l.Dir != "" {
		out = append(out, "CLAUDE_CONFIG_DIR="+l.Dir)
	}
	return append(out, extra...)
}

func (l Login) folder() string {
	u, _ := os.UserHomeDir()
	return cmp.Or(l.Dir, filepath.Join(u, ".claude"))
}

// ask runs a command of Claude Code that calls no model.
func (l Login) ask(args ...string) []byte { return l.within(20*time.Second, args...) }

func (l Login) within(limit time.Duration, args ...string) []byte {
	ctx, stop := context.WithTimeout(context.Background(), limit)
	defer stop()
	c := exec.CommandContext(ctx, "claude", args...)
	c.Env, c.Dir = l.env(), os.TempDir()
	out, _ := c.Output()
	return out
}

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

// when reads "Dec 24 at 9:50pm" in the time zone that stands behind it. The year is not in the text.
func when(s, zone string, now time.Time) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.Local
	}
	for _, f := range []string{"Jan 2 at 3:04pm", "Jan 2 at 3pm"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			t = t.AddDate(now.In(loc).Year(), 0, 0)
			if t.Before(now.AddDate(0, -6, 0)) {
				t = t.AddDate(1, 0, 0)
			}
			return t
		}
	}
	return time.Time{}
}

// logins gives the logins Colony may use, with numbers no older than max. New ones come from Claude Code itself.
func logins(max time.Duration) (ls []Login) {
	locked(func() {
		ls = config().Logins
		known := map[string]Usage{}
		load("usage.json", &known)
		var wait sync.WaitGroup
		for i := range ls {
			ls[i].Usage = known[ls[i].Name]
			if time.Since(ls[i].Asked) >= max {
				wait.Go(ls[i].refresh)
			}
		}
		wait.Wait()
		for _, l := range ls {
			known[l.Name] = l.Usage
		}
		save("usage.json", known)
	})
	return ls
}

// latest is a login with its numbers from now.
func (l Login) latest(max time.Duration) Login {
	for _, x := range logins(max) {
		if x.Name == l.Name {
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

type status struct {
	LoggedIn       *bool // nil when it did not answer
	Email          string
	LoginExpiresAt time.Time
}

func (l Login) status() (s status) {
	json.Unmarshal(l.ask("auth", "status"), &s)
	return s
}

func (s status) in() bool { return s.LoggedIn != nil && *s.LoggedIn }

func (l Login) refuse(until time.Time) {
	locked(func() {
		known := map[string]Usage{}
		load("usage.json", &known)
		u := known[l.Name]
		u.Refused = until.Add(margin)
		known[l.Name] = u
		save("usage.json", known)
	})
}

// room says how much of the coming work a login should get: what is left of its five hours, times what it may use of
// its week each day until the reset. So what would expire first is used first. The tasks on it share its room.
func (l Login) room(running int, now time.Time) float64 {
	five, week := l.Five, l.Week
	if !l.FiveReset.IsZero() && now.After(l.FiveReset) {
		five = 100
	}
	days := 7.0
	if now.Before(l.WeekReset) {
		days = max(0.5, l.WeekReset.Sub(now).Hours()/24)
	} else if !l.WeekReset.IsZero() {
		week = 100
	}
	if l.Read.IsZero() || now.Before(l.Refused) || five <= keep || week <= keep {
		return 0
	}
	return (five - keep) * (week - keep) / days / float64(1+running)
}

// back is when a login that is signed in and has no room gets some again.
func (l Login) back(now time.Time) (at time.Time) {
	if l.Read.IsZero() {
		return at
	}
	if l.Five <= keep {
		at = l.FiveReset
	}
	if l.Week <= keep && l.WeekReset.After(at) {
		at = l.WeekReset
	}
	if l.Refused.After(now) && l.Refused.After(at) {
		at = l.Refused
	}
	return at
}

// rank puts the login that should get the next task first and leaves out those without room.
func rank(ls []Login, running map[string]int, now time.Time) (out []Login) {
	for _, l := range ls {
		if l.room(running[l.Name], now) > 0 {
			out = append(out, l)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		return out[a].room(running[out[a].Name], now) > out[b].room(running[out[b].Name], now)
	})
	return out
}

// trust tells Claude Code on this login that the person trusts a project, the way its page on permissions describes.
// Otherwise each login asks once for each project, and the cloud does not start. Using Colony in a project says it.
func (l Login) trust(project string) error {
	u, _ := os.UserHomeDir()
	f := filepath.Join(cmp.Or(l.Dir, u), ".claude.json")
	if real, err := filepath.EvalSymlinks(f); err == nil {
		f = real
	}
	if all, err := trusting(f, project); project == u || err == nil && all == nil {
		return nil
	}
	// Claude Code changes this file too. It takes this folder as the lock, and so do we.
	for i := 0; os.Mkdir(f+".lock", 0o700) != nil; i++ {
		if i == 50 {
			return fmt.Errorf("%s is in use", f)
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer os.Remove(f + ".lock")
	all, err := trusting(f, project)
	if err != nil || all == nil {
		return err
	}
	return replace(f, all)
}

// trusting is Claude Code's file as it should be to trust a project, or nothing when it already does.
func trusting(file, project string) (map[string]any, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	all := map[string]any{}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber() // so that no number changes on the way through
	if err := d.Decode(&all); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	inside := func(m map[string]any, key string) map[string]any {
		in, ok := m[key].(map[string]any)
		if !ok {
			in = map[string]any{}
			m[key] = in
		}
		return in
	}
	p := inside(inside(all, "projects"), project)
	if p["hasTrustDialogAccepted"] == true {
		return nil, nil
	}
	p["hasTrustDialogAccepted"] = true
	return all, nil
}

func (l Login) String() string {
	if l.Read.IsZero() {
		return fmt.Sprintf("%-12s not signed in, or it has not answered yet: colony login %s", l.Name, l.Name)
	}
	fresh := func(at time.Time, how string) string { // Claude Code does not name an end when a week has just begun
		if at.IsZero() {
			return ""
		}
		return ", new " + at.Local().Format(how)
	}
	s := fmt.Sprintf("%-12s five hours %3.0f%% left%s   week %3.0f%% left%s", l.Name,
		l.Five, fresh(l.FiveReset, "at 15:04"), l.Week, fresh(l.WeekReset, "Mon 15:04"))
	if time.Now().Before(l.Refused) {
		s += "   takes no work until " + l.Refused.Local().Format("Mon 15:04")
	}
	if !l.SignInEnd.IsZero() && time.Until(l.SignInEnd) < 7*24*time.Hour {
		s += "   sign-in ends " + l.SignInEnd.Local().Format("Mon 2 Jan") + ": colony login " + l.Name
	}
	return s
}
