package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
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
	s, _ := keys.ReadString('\n')
	return strings.TrimSpace(s)
}

func yes(q string) bool {
	s := strings.ToLower(question(q + " [Y/n]"))
	return s == "" || strings.HasPrefix(s, "y")
}

func attached(env []string, dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Env, c.Dir, c.Stdin, c.Stdout, c.Stderr = env, dir, os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// setup asks for what Colony cannot know. Everything it asks can be answered with Enter.
func setup() error {
	if i, err := os.Stdin.Stat(); err != nil || i.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("`colony setup` asks a few questions, so run it in a terminal")
	}
	c := config()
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
	} else {
		c.Logins = choose(signed, question("Which may Colony use? Enter for all, or numbers such as 1 3:"))
		save("config.json", c)
	}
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
	for {
		at := question("Add another computer? Its address for ssh, such as me@studio.local, or Enter to go on:")
		if at == "" {
			break
		}
		if err := addComputer(at); err != nil {
			fmt.Println(err)
		}
	}
	c = config()
	now := "no"
	if c.Mode == free {
		now = "yes"
	}
	c.Mode = mode(c.Mode, question("Claude Code checks each step itself and stops what looks risky. Skip all checks instead, as with\n"+
		"--dangerously-skip-permissions? y or n, or Enter for "+now+":"))
	save("config.json", c)
	fmt.Printf("\nThat is %q in %s. Colony also trusts each project in which you use it.\n", c.Mode, home("config.json"))
	wd, _ := os.Getwd()
	if _, err := project(wd); err != nil {
		fmt.Println("Done. In the folder of a project, `colony` opens a chat.")
		return nil
	}
	if yes("\nDo one tiny task in every place now, to see that all works? It takes a minute or two.") {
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
	if !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(n) {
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
	c := config()
	if !slices.ContainsFunc(c.Logins, func(x Login) bool { return x.Name == n }) {
		c.Logins = append(c.Logins, l)
		save("config.json", c)
	}
	logins(0)
	return nil
}

// nameOf shortens me@studio.local to studio, unless that already means something else.
func nameOf(at string, others []Place) string {
	host := at[strings.LastIndex(at, "@")+1:]
	n, _, _ := strings.Cut(host, ".")
	taken := func(p Place) bool { return p.Name == n && p.At != at }
	if net.ParseIP(host) != nil || n == "here" || n == "cloud" || slices.ContainsFunc(others, taken) {
		return at
	}
	return n
}

// addComputer prepares another computer over ssh: Claude Code, and each login once.
func addComputer(at string) error {
	p := Place{At: at, Name: nameOf(at, config().Computers)}
	if _, err := p.sh("true"); err != nil {
		fmt.Printf("ssh does not get in yet: %v\nOn that computer ssh must be on (on a Mac: System Settings, General, Sharing, Remote Login).\n", err)
		if !yes("Let this computer in with your key now? It asks for your password there once.") {
			return nil
		}
		if err := attached(os.Environ(), "", "ssh-copy-id", at); err != nil {
			return fmt.Errorf("%s did not take the key: %v", at, err)
		}
	}
	root, err := p.sh(`echo "$HOME/.local/share/colony"`)
	if err != nil {
		return err
	}
	p.Root = root
	if _, err := p.sh("command -v git"); err != nil {
		return fmt.Errorf("git is missing on %s", p.Name)
	}
	if _, err := p.sh("command -v claude"); err != nil {
		if !yes("Claude Code is missing on " + p.Name + ". Install it there with Anthropic's installer?") {
			return nil
		}
		if err := attached(os.Environ(), "", "ssh", at, "curl -fsSL https://claude.ai/install.sh | bash"); err != nil {
			return err
		}
	}
	for _, l := range config().Logins {
		var there status
		if s, _ := p.sh(l.there(p) + "claude auth status"); json.Unmarshal([]byte(s), &there) == nil && there.in() {
			continue
		}
		fmt.Printf("\nSign in to %s on %s:\n", l.Name, p.Name)
		if err := attached(os.Environ(), "", "ssh", "-t", at, path+l.there(p)+"claude auth login"); err != nil {
			return fmt.Errorf("the sign-in there did not work: %v", err)
		}
	}
	c := config()
	c.Computers = append(slices.DeleteFunc(c.Computers, func(x Place) bool { return x.Name == p.Name }), p)
	save("config.json", c)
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
	tests := []options{{On: "here"}}
	for _, p := range c.Computers {
		tests = append(tests, options{On: p.Name})
	}
	if github(repo) {
		for _, l := range c.Logins {
			tests = append(tests, options{On: "cloud", Login: l.Name})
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
				fmt.Printf("NO   %-8s %-12s %v\n", o.On, o.Login, err)
			} else {
				fmt.Printf("ok   %-8s %-12s %3.0f s   %s\n", o.On, j.Login, time.Since(begin).Seconds(), title(j.Answer))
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
