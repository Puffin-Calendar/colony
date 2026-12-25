package main

import (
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
)

// Login is one Claude Code sign-in: a folder that CLAUDE_CONFIG_DIR points to. The usual one, ~/.claude, has no Dir.
type Login struct {
	Name  string `json:"name"`
	Dir   string `json:"dir,omitempty"`
	Usage `json:"-"`
}

// Usage is what Claude Code says about a login.
type Usage struct {
	Five      float64   `json:"five"` // percent left of the five hours
	Week      float64   `json:"week"` // percent left of the week
	FiveReset time.Time `json:"five_reset"`
	WeekReset time.Time `json:"week_reset"`
	Read      time.Time `json:"read"`    // zero when it said nothing: not signed in
	Refused   time.Time `json:"refused"` // it takes no work until then
	SignInEnd time.Time `json:"signin_end"`
}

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

// ask runs a command of Claude Code that calls no model.
func (l Login) ask(args ...string) []byte {
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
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
			if time.Since(ls[i].Read) < max {
				continue
			}
			wait.Add(1)
			go func(l *Login) { defer wait.Done(); l.refresh() }(&ls[i])
		}
		wait.Wait()
		for _, l := range ls {
			known[l.Name] = l.Usage
		}
		save("usage.json", known)
	})
	return ls
}

func (l *Login) refresh() {
	var who struct{ LoginExpiresAt time.Time }
	json.Unmarshal(l.ask("auth", "status"), &who)
	u, ok := usage(string(l.ask("-p", "/usage")), time.Now())
	if !ok {
		u.Read = time.Time{}
	}
	u.Refused, u.SignInEnd = l.Refused, who.LoginExpiresAt
	l.Usage = u
}

func (l Login) refuse(until time.Time) {
	locked(func() {
		known := map[string]Usage{}
		load("usage.json", &known)
		u := known[l.Name]
		u.Refused = until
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
	if now.After(l.WeekReset) {
		week = 100
	} else {
		days = max(0.5, l.WeekReset.Sub(now).Hours()/24)
	}
	if l.Read.IsZero() || now.Before(l.Refused) || five <= keep || week <= keep {
		return 0
	}
	return (five - keep) * (week - keep) / days / float64(1+running)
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

// trusts says whether the person has told Claude Code on this login that they trust this project. Only they can.
func (l Login) trusts(repo string) bool {
	f := filepath.Join(l.Dir, ".claude.json")
	if l.Dir == "" {
		u, _ := os.UserHomeDir()
		f = filepath.Join(u, ".claude.json")
	}
	var c struct {
		Projects map[string]struct{ HasTrustDialogAccepted bool }
	}
	b, _ := os.ReadFile(f)
	json.Unmarshal(b, &c)
	return c.Projects[repo].HasTrustDialogAccepted
}

func (l Login) String() string {
	if l.Read.IsZero() {
		return fmt.Sprintf("%-12s not signed in: colony login %s", l.Name, l.Name)
	}
	s := fmt.Sprintf("%-12s five hours %3.0f%% left, new at %s   week %3.0f%% left, new %s", l.Name,
		l.Five, l.FiveReset.Local().Format("15:04"), l.Week, l.WeekReset.Local().Format("Mon 15:04"))
	if time.Now().Before(l.Refused) {
		s += "   takes no work until " + l.Refused.Local().Format("Mon 15:04")
	}
	if !l.SignInEnd.IsZero() && time.Until(l.SignInEnd) < 7*24*time.Hour {
		s += "   sign-in ends " + l.SignInEnd.Local().Format("Mon 2 Jan") + ": colony login " + l.Name
	}
	return s
}
