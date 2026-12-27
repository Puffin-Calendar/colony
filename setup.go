package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var keys = bufio.NewReader(os.Stdin)

func question(q string) string {
	fmt.Print(q + " ")
	s, err := keys.ReadString('\n')
	if err != nil {
		fail(fmt.Errorf("\nnobody is there to answer"))
	}
	return strings.TrimSpace(s)
}

func terminal() bool {
	in, err := os.Stdin.Stat()
	null, _ := os.Stat(os.DevNull)
	return err == nil && in.Mode()&os.ModeCharDevice != 0 && !os.SameFile(in, null)
}

// yes asks a question that Enter answers in the usual way. Where nobody can answer it is no.
func yes(q string, usual bool) bool {
	if !terminal() {
		return false
	}
	s := strings.ToLower(question(q + map[bool]string{true: " [Y/n]", false: " [y/N]"}[usual]))
	return s == "" && usual || strings.HasPrefix(s, "y")
}

func attached(env []string, dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Env, c.Dir, c.Stdin, c.Stdout, c.Stderr = env, dir, os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// claude makes sure that Claude Code is there.
func claude() error {
	if _, err := exec.LookPath("claude"); err == nil {
		return nil
	}
	if yes("Claude Code is missing. Install it with Anthropic's installer?", true) {
		return attached(os.Environ(), "", "sh", "-c", "curl -fsSL https://claude.ai/install.sh | bash")
	}
	return fmt.Errorf("Claude Code is not installed: https://code.claude.com/docs/en/setup")
}

// known finds the logins on this computer and asks which of them Colony may use. It is false when there is none.
func known() bool {
	all := folders()
	in := make([]status, len(all))
	var wait sync.WaitGroup
	for i, l := range all {
		wait.Go(func() { in[i] = l.status() })
	}
	wait.Wait()
	fmt.Println("\nLogins of Claude Code on this computer:")
	var signed []Login
	for i, l := range all {
		if in[i].in() {
			signed = append(signed, l)
			fmt.Printf("  %d  %-14s %s\n", len(signed), l.Name, in[i].Email)
		}
	}
	if len(signed) == 0 {
		fmt.Println("  none yet")
		return false
	}
	if len(signed) > 1 && terminal() {
		signed = choose(signed, question("Which may Colony use? Enter for all, or numbers such as 1 3:"))
	}
	fail(settings(func(c *Config) { c.Logins = signed }))
	return true
}

// setup asks for what Colony cannot know. Everything it asks can be answered with Enter.
func setup() error {
	if !terminal() {
		return fmt.Errorf("`colony setup` asks a few questions, so run it in a terminal")
	}
	known()
	for {
		n := question("Add another login? A name for it, such as work, or Enter to go on:")
		if n == "" {
			break
		}
		if err := signIn(n); err != nil {
			fmt.Println(err)
		}
	}
	if len(config().Logins) == 0 {
		return fmt.Errorf("Colony needs at least one login")
	}
	if yes("Add another computer?", false) {
		if err := computer(); err != nil {
			fmt.Println(err)
		}
	}
	now := "no"
	if config().Mode == free {
		now = "yes"
	}
	answer := question("Claude Code checks each step itself and stops what looks risky. Skip all checks instead, as with\n" +
		"--dangerously-skip-permissions? y or n, or Enter for " + now + ":")
	if err := settings(func(c *Config) { c.Mode = mode(c.Mode, answer) }); err != nil {
		return err
	}
	fmt.Printf("\nThat is %q in %s. Colony also trusts each project in which you use it.\n", config().Mode, home("config.json"))
	wd, _ := os.Getwd()
	if _, err := project(wd); err != nil {
		fmt.Println("Done. In the folder of a project, `colony` opens a chat.")
		return nil
	}
	if yes("\nDo one tiny task in every place now, to see that all works? It takes a minute or two.", true) {
		return check()
	}
	return nil
}

// mode is Claude Code's permission mode after this answer. Another one than these two was chosen by hand and stays.
func mode(now, answer string) string {
	switch a := strings.ToLower(answer); {
	case strings.HasPrefix(a, "y"):
		return free
	case strings.HasPrefix(a, "n") && now == free:
		return checked
	}
	return now
}

func choose(all []Login, answer string) []Login {
	var out []Login
	for _, n := range regexp.MustCompile(`\d+`).FindAllString(answer, -1) {
		if i, _ := strconv.Atoi(n); i > 0 && i <= len(all) {
			out = append(out, all[i-1])
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

func signIn(n string) error {
	if !names.MatchString(n) {
		return fmt.Errorf("a name has small letters, digits and -")
	}
	u, _ := os.UserHomeDir()
	l := Login{Name: n, Dir: filepath.Join(u, ".claude-"+n)}
	if n == "main" {
		l.Dir = ""
	}
	if err := attached(l.env(), u, "claude", "auth", "login"); err != nil {
		return fmt.Errorf("the sign-in did not work: %v", err)
	}
	var one Login // the first login, when this one is new
	err := settings(func(c *Config) {
		if !slices.ContainsFunc(c.Logins, func(x Login) bool { return x.Name == n }) {
			c.Logins = append(c.Logins, l)
			one = c.Logins[0]
		}
	})
	if err != nil {
		return err
	}
	if one.Name != "" && one.Name != n && yes("Use the settings and skills of "+one.Name+" there too?", true) {
		fmt.Println(share(one, l))
	}
	logins(0)
	return nil
}

// check does one tiny task in every place, all at the same time, and says what works.
func check() error {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return fmt.Errorf("go to the folder of a project first: the check needs one")
	}
	c := config()
	if len(c.Logins) == 0 {
		return fmt.Errorf("Colony knows no login yet: colony setup")
	}
	tests := []options{{On: "here", Once: true}}
	others, _ := computers(repo)
	for _, o := range others {
		if o.awake() {
			tests = append(tests, options{On: o.Name, Once: true})
		}
	}
	if github(repo) {
		for _, l := range c.Logins {
			tests = append(tests, options{On: "cloud", Login: l.Name, Once: true})
		}
	}
	var wait sync.WaitGroup
	var one sync.Mutex
	bad := 0
	for _, o := range tests {
		wait.Go(func() {
			begin := time.Now()
			j, err := run("Say in one short line what this project is. Change no file.", o, io.Discard)
			one.Lock()
			defer one.Unlock()
			if err != nil {
				bad++
				fmt.Printf("NO   %-12s %-12s %v\n", o.On, o.Login, err)
			} else {
				fmt.Printf("ok   %-12s %-12s %3.0f s   %s\n", o.On, j.Login, time.Since(begin).Seconds(), title(j.Answer))
			}
			if j != nil && j.drop() == nil {
				j.forget()
			}
		})
	}
	wait.Wait()
	if bad > 0 {
		return fmt.Errorf("%d of %d do not work yet", bad, len(tests))
	}
	return nil
}
