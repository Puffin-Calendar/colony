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
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Login is an account of Claude Code on this computer: a folder that CLAUDE_CONFIG_DIR points to. The usual one,
// ~/.claude, has no Dir.
type Login struct {
	ID          string  `json:"name"` // from its folder. All records use it, so it never changes and nobody gets to see it
	Dir         string  `json:"dir,omitempty"`
	Label       string  `json:"label,omitempty"` // the name that the person gave it; without one it comes from the email
	Keep        float64 `json:"keep,omitempty"`  // percent of each window that stays free unless the person allows it
	Name, Email string  `json:"-"`               // what people see, filled in by named
	Usage       `json:"-"`
}

// accounts gives the accounts Colony may use, with their names.
func accounts() []Login {
	ls := config().Logins
	for i := range ls {
		ls[i].Email = ls[i].email()
	}
	return named(ls)
}

// named fills in the names: what the person chose, else what stands before the @, with the domain's first part when
// others have that too, and a number when even that is not enough. Emails count also where the person chose a name, so
// that a new name for one account changes no other.
func named(ls []Login) []Login {
	first := func(l Login) (name, domain string) {
		name, domain, _ = strings.Cut(l.Email, "@")
		domain, _, _ = strings.Cut(domain, ".")
		return cmp.Or(name, called(l.ID)), domain
	}
	same, taken := map[string]int{}, map[string]bool{}
	for _, l := range ls {
		name, _ := first(l)
		same[strings.ToLower(name)]++
		if l.Label != "" && !strings.EqualFold(l.Label, name) {
			same[strings.ToLower(l.Label)]++
		}
		taken[strings.ToLower(l.Label)] = true
	}
	for i, l := range ls {
		name, domain := first(l)
		if l.Label != "" {
			name = l.Label
		} else {
			if same[strings.ToLower(name)] > 1 && domain != "" {
				name += "-" + domain
			}
			for n, base := 2, name; taken[strings.ToLower(name)]; n++ {
				name = fmt.Sprintf("%s-%d", base, n)
			}
			taken[strings.ToLower(name)] = true
		}
		ls[i].Name = name
	}
	return ls
}

// called is the name of an account of which nothing is known but its folder.
func called(id string) string {
	if id == "main" {
		return "first account"
	}
	return id
}

// labels gives the names for the ids that records hold, and how wide a column with them has to be.
func labels() (name func(id string) string, wide int) {
	ls := accounts()
	wide = 12
	for _, l := range ls {
		wide = max(wide, utf8.RuneCountInString(l.Name))
	}
	return func(id string) string {
		if i := slices.IndexFunc(ls, func(l Login) bool { return l.ID == id }); i >= 0 {
			return ls[i].Name
		}
		return called(id)
	}, wide
}

// account finds the one that the person means, by its name or email. The id comes last: an older Colony on another
// computer sends it.
func account(ls []Login, who string) (Login, error) {
	for _, by := range []func(l Login) string{func(l Login) string { return l.Name }, func(l Login) string { return l.Email }, func(l Login) string { return l.ID }} {
		if i := slices.IndexFunc(ls, func(l Login) bool { return who != "" && strings.EqualFold(by(l), who) }); i >= 0 {
			return ls[i], nil
		}
	}
	var all []string
	for _, l := range ls {
		all = append(all, l.Name)
	}
	return Login{}, fmt.Errorf("no account is called %q. Colony has: %s", who, strings.Join(all, ", "))
}

// rename changes the name that people see, and nothing else.
func rename(ls []Login, id, to string) error {
	if to = strings.Join(strings.Fields(to), " "); to == "" {
		return fmt.Errorf("which new name?")
	}
	at := -1
	for i, l := range ls {
		if l.ID == id {
			at = i
		} else if strings.EqualFold(l.Name, to) || strings.EqualFold(l.Email, to) {
			return fmt.Errorf("another account is called %s already", to)
		}
	}
	if at >= 0 {
		ls[at].Label = to
	}
	return nil
}

// folders finds what may be an account on this computer: ~/.claude and ~/.claude-*. What Colony knows of one stays.
func folders() []Login {
	u, _ := os.UserHomeDir()
	all := []Login{{ID: "main"}}
	dirs, _ := filepath.Glob(filepath.Join(u, ".claude-*"))
	for _, d := range dirs {
		// Claude Code keeps lock folders next to its own, such as ~/.claude-work.lock.
		if i, err := os.Stat(d); err == nil && i.IsDir() && !strings.HasSuffix(d, ".lock") {
			all = append(all, Login{ID: strings.TrimPrefix(filepath.Base(d), ".claude-"), Dir: d})
		}
	}
	for _, l := range config().Logins {
		if i := slices.IndexFunc(all, func(x Login) bool { return x.Dir == l.Dir }); i >= 0 {
			all[i] = l
		}
	}
	return all
}

// env is the environment for a Claude Code on this account: without what belongs to a session around us, and without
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

// file is where Claude Code keeps what it knows of the account.
func (l Login) file() string {
	u, _ := os.UserHomeDir()
	return filepath.Join(cmp.Or(l.Dir, u), ".claude.json")
}

// email is all that Colony reads of the account. It never leaves this computer.
func (l Login) email() string {
	var f struct{ OauthAccount struct{ EmailAddress string } }
	b, _ := os.ReadFile(l.file())
	json.Unmarshal(b, &f)
	return f.OauthAccount.EmailAddress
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
	LoginExpiresAt time.Time
}

func (l Login) status() (s status) {
	json.Unmarshal(l.ask("auth", "status"), &s)
	return s
}

func (s status) in() bool { return s.LoggedIn != nil && *s.LoggedIn }

// trust tells Claude Code on this account that the person trusts a project, the way its page on permissions describes.
// Otherwise each account asks once for each project, and the cloud does not start. Using Colony in a project says it.
func (l Login) trust(project string) error {
	u, _ := os.UserHomeDir()
	f := l.file()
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

// String says what is left on it.
func (l Login) String() string {
	if l.Read.IsZero() {
		return "not signed in, or it has not answered yet: colony login " + l.Name
	}
	fresh := func(at time.Time, how string) string { // Claude Code does not name an end when a week has just begun
		if at.IsZero() {
			return ""
		}
		return ", new " + at.Local().Format(how)
	}
	s := fmt.Sprintf("five hours %3.0f%% left%s   week %3.0f%% left%s",
		l.Five, fresh(l.FiveReset, "at 15:04"), l.Week, fresh(l.WeekReset, "Mon 15:04"))
	if l.Asked.Sub(l.Read) > time.Minute {
		s += "   as of " + l.Read.Local().Format("Mon 15:04") + ", it has not answered since"
	}
	if l.Keep > 0 {
		s += fmt.Sprintf("   keeps %.0f%%", l.Keep)
	}
	if time.Now().Before(l.Refused) {
		s += "   takes no work until " + l.Refused.Local().Format("Mon 15:04")
	}
	if !l.SignInEnd.IsZero() && time.Until(l.SignInEnd) < 7*24*time.Hour {
		s += "   sign-in ends " + l.SignInEnd.Local().Format("Mon 2 Jan") + ": colony login " + l.Name
	}
	return s
}
