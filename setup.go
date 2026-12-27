package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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

// known finds the accounts on this computer and lets the person choose, or else takes all. It is false when there is none.
func known(ask bool) bool {
	all := folders()
	in := make([]status, len(all))
	var wait sync.WaitGroup
	for i, l := range all {
		wait.Go(func() { in[i] = l.status() })
	}
	wait.Wait()
	var ls []Login
	for i, l := range all {
		if in[i].in() {
			l.Email = l.email()
			ls = append(ls, l)
		}
	}
	for done := len(ls) == 0; !done; {
		ls = named(ls)
		q := `Press Enter to go on, or type "add" to sign in with another email too:`
		if len(ls) == 1 {
			fmt.Println("\nYou are signed in to Claude Code" + strings.TrimSuffix(" as "+ls[0].Email, " as ") + ".")
		} else {
			fmt.Printf("\nColony found %d Claude accounts:\n", len(ls))
			for i, l := range ls {
				fmt.Printf("  %d  %-14s %s\n", i+1, l.Name, l.Email)
			}
			q = `Press Enter to use them all. Or type the numbers to use, such as 2, or "rename 1 <new name>", or "add" for one more:`
		}
		if !ask {
			break
		}
		ls, done = answered(ls, question(q))
	}
	if len(ls) > 0 {
		fail(settings(func(c *Config) { c.Logins = ls }))
	}
	return len(ls) > 0
}

// answered does what the person said to the list of accounts, and is true when they are done with it.
func answered(ls []Login, answer string) ([]Login, bool) {
	what, rest, _ := strings.Cut(answer, " ")
	var err error
	switch chosen := choose(ls, answer); {
	case answer == "":
		return ls, true
	case strings.EqualFold(what, "add"):
		ls, err = add(ls)
	case strings.EqualFold(what, "rename"):
		n, to, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if one := choose(ls, n); len(one) != 1 {
			err = fmt.Errorf("which one? Type its number, such as: rename 1 Work")
		} else {
			err = rename(ls, one[0].ID, to)
		}
	case len(chosen) > 0:
		return chosen, true
	default:
		err = fmt.Errorf("that is none of the answers")
	}
	if err != nil {
		fmt.Println(err)
	}
	return ls, false
}

// setup asks for what Colony cannot know. Everything it asks can be answered with Enter.
func setup() error {
	if !terminal() {
		return fmt.Errorf("`colony setup` asks a few questions, so run it in a terminal")
	}
	if !known(true) {
		question("You are not signed in to Claude Code yet. Press Enter to sign in:")
		if _, err := add(nil); err != nil {
			return err
		} else if !known(true) {
			return fmt.Errorf("the sign-in did not work")
		}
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

// choose gives the accounts with these numbers, or none when the answer is anything else.
func choose(all []Login, answer string) (out []Login) {
	for _, n := range strings.FieldsFunc(answer, func(r rune) bool { return r == ' ' || r == ',' }) {
		i, err := strconv.Atoi(n)
		if err != nil || i < 1 || i > len(all) {
			return nil
		}
		if !slices.ContainsFunc(out, func(l Login) bool { return l.ID == all[i-1].ID }) {
			out = append(out, all[i-1])
		}
	}
	return out
}

// enter signs in again to the account that the person names, or else to a new one.
func enter(who string) error {
	ls := accounts()
	if len(ls) == 0 && known(false) { // what is signed in already belongs to it too
		ls = accounts()
	}
	if who != "" {
		l, err := account(ls, who)
		if err == nil {
			err = l.signIn(ls)
		}
		if err != nil {
			return err
		}
	} else {
		more, err := add(ls)
		if err != nil {
			return err
		}
		l := more[len(more)-1]
		if err := settings(func(c *Config) { c.Logins = append(c.Logins, l) }); err != nil {
			return err
		}
		fmt.Println("Added " + strings.TrimSpace(l.Name+" "+l.Email) + ".")
	}
	logins(0)
	return nil
}

// add signs in to an account that is not among these and puts it behind them. The first one gets the usual folder, and
// each other one a new folder, which goes again when nothing comes of it.
func add(ls []Login) ([]Login, error) {
	l := Login{ID: "main"}
	if len(ls) > 0 {
		used := map[string]Usage{} // also by accounts that are gone, whose tasks still name them
		load("usage.json", &used)
		u, _ := os.UserHomeDir()
		for n := 2; ; n++ {
			l.ID = fmt.Sprint("account-", n)
			l.Dir = filepath.Join(u, ".claude-"+l.ID)
			if _, old := used[l.ID]; old {
				continue
			} else if err := os.Mkdir(l.Dir, 0o700); err == nil {
				break
			} else if !os.IsExist(err) {
				return ls, err
			}
		}
	}
	if err := l.signIn(ls); err != nil {
		if l.Dir != "" {
			os.RemoveAll(l.Dir)
			os.RemoveAll(l.Dir + ".lock")
		}
		return ls, err
	}
	l.Email = l.email()
	out := named(append(slices.Clone(ls), l))
	if len(ls) > 0 && yes("Use the settings and skills of "+out[0].Name+" there too?", true) {
		fmt.Println(share(out[0], l))
	}
	return out, nil
}

// signIn opens Claude Code's sign-in. One that ends on another of these accounts is undone: both folders would use up
// the same plan, and Colony would count it twice.
func (l Login) signIn(ls []Login) error {
	stop := make(chan os.Signal, 1) // Ctrl-C ends the sign-in, and we still have to tidy up
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)
	u, _ := os.UserHomeDir()
	was := l.email()
	if err := attached(l.env(), u, "claude", "auth", "login"); err != nil {
		return fmt.Errorf("the sign-in did not work: %v", err)
	} else if s := l.status(); s.LoggedIn != nil && !s.in() {
		return fmt.Errorf("the sign-in did not work")
	}
	now := l.email()
	for _, x := range ls {
		if now != "" && x.ID != l.ID && strings.EqualFold(x.Email, now) && !strings.EqualFold(was, now) {
			l.ask("auth", "logout")
			return fmt.Errorf("Colony already has %s: it is the account %s. So this sign-in was undone and nothing was added.\n"+
				"To sign in to that one again: colony login %[2]s", now, x.Name)
		}
	}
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
		return fmt.Errorf("Colony knows no account yet: colony setup")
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
			tests = append(tests, options{On: "cloud", Login: l.ID, Once: true})
		}
	}
	var wait sync.WaitGroup
	var one sync.Mutex
	bad := 0
	name, wide := labels()
	for _, o := range tests {
		wait.Go(func() {
			begin := time.Now()
			j, err := run("Say in one short line what this project is. Change no file.", o, io.Discard)
			one.Lock()
			defer one.Unlock()
			if err != nil {
				bad++
				fmt.Printf("NO   %-12s %-*s %v\n", o.On, wide, name(o.Login), err)
			} else {
				fmt.Printf("ok   %-12s %-*s %3.0f s   %s\n", o.On, wide, name(j.Login), time.Since(begin).Seconds(), title(j.Answer))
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
