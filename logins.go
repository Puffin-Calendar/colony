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
	"strings"
	"time"
)

// Login is one Claude Code sign-in: a folder that CLAUDE_CONFIG_DIR points to. The usual one, ~/.claude, has no Dir.
type Login struct {
	Name  string `json:"name"`
	Dir   string `json:"dir,omitempty"`
	Usage `json:"-"`
}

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
	if l.Asked.Sub(l.Read) > time.Minute {
		s += "   as of " + l.Read.Local().Format("Mon 15:04") + ", it has not answered since"
	}
	if time.Now().Before(l.Refused) {
		s += "   takes no work until " + l.Refused.Local().Format("Mon 15:04")
	}
	if !l.SignInEnd.IsZero() && time.Until(l.SignInEnd) < 7*24*time.Hour {
		s += "   sign-in ends " + l.SignInEnd.Local().Format("Mon 2 Jan") + ": colony login " + l.Name
	}
	return s
}
