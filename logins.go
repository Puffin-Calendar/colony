package main

import (
	"context"
	"encoding/json"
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

// Login is one Claude Code sign-in: a folder that CLAUDE_CONFIG_DIR points to. The usual one has no Dir.
type Login struct {
	Name  string    `json:"name"`
	Dir   string    `json:"dir"`
	Five  float64   `json:"five"` // percent left of the five hours
	Week  float64   `json:"week"` // percent left of the week
	FiveR time.Time `json:"five_resets"`
	WeekR time.Time `json:"week_resets"`
	Read  time.Time `json:"read"`
	Shut  time.Time `json:"shut"` // refused by Claude Code until then
}

const keep = 10 // percent of each window that stays free for the person

// logins finds every sign-in on this computer: ~/.claude and ~/.claude-*.
func logins() []Login {
	home, _ := os.UserHomeDir()
	all := []Login{{Name: "main"}}
	dirs, _ := filepath.Glob(filepath.Join(home, ".claude-*"))
	for _, d := range dirs {
		if i, err := os.Stat(d); err == nil && i.IsDir() {
			all = append(all, Login{Name: strings.TrimPrefix(filepath.Base(d), ".claude-"), Dir: d})
		}
	}
	known := map[string]Login{}
	load("usage.json", &known)
	for i, l := range all {
		if k, ok := known[l.Name]; ok {
			k.Dir = l.Dir
			all[i] = k
		}
	}
	return all
}

// env is the environment of a Claude Code on this login, without what belongs to a session around us and without keys
// that would bill an API account instead of the plan.
func (l Login) env(extra ...string) []string {
	var out []string
	for _, e := range os.Environ() {
		n, _, _ := strings.Cut(e, "=")
		if n == "CLAUDECODE" || n == "CLAUDE_CONFIG_DIR" || strings.HasPrefix(n, "CLAUDE_CODE_") || strings.HasPrefix(n, "ANTHROPIC_") {
			continue
		}
		out = append(out, e)
	}
	if l.Dir != "" {
		out = append(out, "CLAUDE_CONFIG_DIR="+l.Dir)
	}
	return append(out, extra...)
}

var line = regexp.MustCompile(`(?m)^Current (session|week \(all models\)): (\d+)% used.*?(?:resets (.+?))?(?: \((.+?)\))?$`)

// read understands the text of `claude -p /usage`.
func (l *Login) read(text string, now time.Time) bool {
	found := 0
	for _, m := range line.FindAllStringSubmatch(text, -1) {
		used, _ := strconv.ParseFloat(m[2], 64)
		at := when(m[3], m[4], now)
		if m[1] == "session" {
			l.Five, l.FiveR = 100-used, at
		} else {
			l.Week, l.WeekR = 100-used, at
		}
		found++
	}
	if found == 2 {
		l.Read = now
	}
	return found == 2
}

// when reads "Dec 24 at 9:50pm" in the zone that stands behind it.
func when(s, zone string, now time.Time) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.Local
	}
	for _, f := range []string{"Jan 2 at 3:04pm", "Jan 2 at 3pm", "3:04pm", "3pm"} {
		t, err := time.ParseInLocation(f, s, loc)
		if err != nil {
			continue
		}
		n := now.In(loc)
		month, day := t.Month(), t.Day()
		if !strings.Contains(f, "Jan") {
			month, day = n.Month(), n.Day()
		}
		t = time.Date(n.Year(), month, day, t.Hour(), t.Minute(), 0, 0, loc)
		if t.Before(n.AddDate(0, 0, -30)) {
			t = t.AddDate(1, 0, 0)
		} else if t.Before(n) && !strings.Contains(f, "Jan") {
			t = t.AddDate(0, 0, 1)
		}
		return t
	}
	return time.Time{}
}

// refresh asks Claude Code itself what is left on each login, all at once. No model is called.
func refresh(ls []Login) []Login {
	var wait sync.WaitGroup
	for i := range ls {
		wait.Add(1)
		go func(l *Login) {
			defer wait.Done()
			ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
			defer stop()
			c := exec.CommandContext(ctx, "claude", "-p", "/usage")
			c.Env, c.Dir = l.env(), os.TempDir()
			out, _ := c.Output()
			if !l.read(string(out), time.Now()) {
				l.Read = time.Time{} // not signed in, or nothing said: it gets no work
			}
		}(&ls[i])
	}
	wait.Wait()
	known := map[string]Login{}
	for _, l := range ls {
		known[l.Name] = l
	}
	save("usage.json", known)
	return ls
}

// fresh returns the logins with numbers no older than max.
func fresh(max time.Duration) []Login {
	ls := logins()
	for _, l := range ls {
		if !l.Read.IsZero() && time.Since(l.Read) < max {
			return ls
		}
	}
	return refresh(ls)
}

// room says how much work a login should get now: what is left of its five hours, times how much of its week it may
// use each day until the reset. So what expires first is used first. Work that already runs there divides it.
func (l Login) room(running int, now time.Time) float64 {
	five, week := l.Five, l.Week
	if !l.FiveR.IsZero() && now.After(l.FiveR) {
		five = 100
	}
	if !l.WeekR.IsZero() && now.After(l.WeekR) {
		week = 100
	}
	if l.Read.IsZero() || now.Before(l.Shut) || five <= keep || week <= keep {
		return 0
	}
	days := 7.0
	if now.Before(l.WeekR) {
		days = max(0.5, l.WeekR.Sub(now).Hours()/24)
	}
	return (five - keep) * (week - keep) / days / float64(1+running)
}

// rank puts the login that should get the next work first; those without room are left out.
func rank(ls []Login, running map[string]int, now time.Time) []Login {
	var out []Login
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

func home(p ...string) string {
	h := os.Getenv("COLONY_DIR")
	if h == "" {
		u, _ := os.UserHomeDir()
		h = filepath.Join(u, ".local", "share", "colony")
	}
	return filepath.Join(append([]string{h}, p...)...)
}

func load(name string, v any) {
	if b, err := os.ReadFile(home(name)); err == nil {
		json.Unmarshal(b, v)
	}
}

// save replaces a file in one step, so nobody ever reads half of it.
func save(name string, v any) {
	b, _ := json.MarshalIndent(v, "", " ")
	p := home(name)
	os.MkdirAll(filepath.Dir(p), 0o700)
	t := p + "." + strconv.Itoa(os.Getpid())
	if os.WriteFile(t, b, 0o600) == nil {
		os.Rename(t, p)
	}
}
