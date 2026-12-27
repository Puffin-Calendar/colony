package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNames(t *testing.T) {
	for _, c := range []struct{ accounts, want string }{ // each is id, email and label
		{"main:ana@acme.example", "ana"},
		{"main: team:ana@acme.example", "first account, ana"},
		{"main:ana@acme.example team:Ana@gmail.example", "ana-acme, Ana-gmail"},
		{"main:ana@acme.example team:ana@acme.example x:bo@acme.example", "ana-acme, ana-acme-2, bo"},
		{"main:ana@acme.example team:ana@gmail.example:Home", "ana-acme, Home"},
		{"main:ana@acme.example team:bo@gmail.example:ana", "ana-acme, ana"},
		{"team:team@acme.example main:nonsense@ x:@nobody team:", "team-acme, nonsense, x, team"},
		{"main:ana@acme.example team:ana@gmail.example x:bo@acme.example:Ana-Acme", "ana-acme-2, ana-gmail, Ana-Acme"},
	} {
		var ls []Login
		for _, a := range strings.Fields(c.accounts) {
			f := append(strings.Split(a, ":"), "")
			ls = append(ls, Login{ID: f[0], Email: f[1], Label: f[2]})
		}
		var got []string
		for _, l := range named(ls) {
			got = append(got, l.Name)
		}
		if s := strings.Join(got, ", "); s != c.want {
			t.Errorf("%s: %s, want %s", c.accounts, s, c.want)
		}
	}
}

func signed(dir, email string) {
	put(dir, ".claude.json", `{"secret":"s3cret","oauthAccount":{"emailAddress":"`+email+`","organizationName":"s3cret"}}`)
}

func refuses(t *testing.T, want string, args ...string) {
	t.Helper()
	if out, err := colony(args...).CombinedOutput(); err == nil || !strings.Contains(string(out), want) {
		t.Errorf("%q should be refused with %q: %v %s", args, want, err, out)
	}
}

func TestRename(t *testing.T) {
	_, dir := world(t, "a", "b")
	signed(dir("a"), "ana@acme.example")
	signed(dir("b"), "bo@acme.example")
	says(t, "rename", "ANA", "My  Work")
	if ls := accounts(); ls[0].Name != "My Work" || ls[0].ID != "a" || ls[0].Dir != dir("a") || ls[1].Name != "bo" {
		t.Error(ls)
	}
	refuses(t, "new name", "rename", "bo", " ")
	refuses(t, "already", "rename", "bo", "my work")
	refuses(t, "already", "rename", "bo", "Ana@acme.example")
	refuses(t, "no account is called", "rename", "ana", "x")
	refuses(t, "My Work, bo", "run", "--on", "here", "--account", "zoe", "Add a line")
	s := says(t, "where")
	if !strings.Contains(s, "My Work") || !strings.Contains(s, "ana@acme.example") || strings.Contains(s, "s3cret") {
		t.Error(s)
	}
	for _, who := range []string{"MY work", "ANA@acme.example"} {
		if s := says(t, "run", "--on", "here", "--account", who, "Add a line"); !strings.Contains(s, "(here, account My Work)") {
			t.Error(who, s)
		}
	}
	says(t, "rename", "ana@acme.example", "ana") // back again, with other letters or not
	says(t, "rename", "ana", "Ana")
}

// Records hold the id, so a task, its place in the counts and its history follow the new name.
func TestRenameWhileATaskRuns(t *testing.T) {
	_, dir := world(t, "a")
	signed(dir("a"), "ana@acme.example")
	t.Setenv("FAKE_WORK", "5") // longer than the three commands below
	var out bytes.Buffer
	c := colony("run", "--on", "here", "--account", "ana", "Add a line")
	c.Stdout, c.Stderr = &out, &out
	c.Start()
	atWork(t, 1)
	says(t, "rename", "ana", "Work")
	if s := says(t, "jobs"); !strings.HasPrefix(s, "running") || !strings.Contains(s, " Work ") {
		t.Error(s)
	}
	if s := says(t, "where"); !strings.HasPrefix(s, "Work ") || !strings.Contains(s, "  1 running") {
		t.Error("it still runs there:", s)
	}
	if err := c.Wait(); err != nil || !strings.Contains(out.String(), "(here, account ana)") || !strings.Contains(out.String(), "(here, account Work), branch") {
		t.Error(err, out.String())
	}
	if s := says(t, "stats"); !strings.Contains(s, "\nWork ") || strings.Contains(s, "ana") {
		t.Error(s)
	}
}

func TestSignInTwice(t *testing.T) {
	_, dir := world(t, "a")
	signed(dir("a"), "ana@acme.example")
	folders := func() string {
		all, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".claude*"))
		return strings.Join(all, " ")
	}
	before := folders()
	t.Setenv("FAKE_EMAIL", "ANA@acme.example")
	refuses(t, "it is the account ana", "login")
	t.Setenv("FAKE_CANCEL", "1")
	refuses(t, "did not work", "login")
	t.Setenv("FAKE_CANCEL", "")
	if len(config().Logins) != 1 || folders() != before {
		t.Error("something was left behind:", config().Logins, folders())
	}

	t.Setenv("FAKE_EMAIL", "ana@gmail.example")
	if s := says(t, "login"); !strings.Contains(s, "Added ana-gmail ana@gmail.example.") {
		t.Error(s)
	}
	says(t, "login", "Ana-Gmail") // the same one again is fine
	t.Setenv("FAKE_EMAIL", "ana@acme.example")
	refuses(t, "it is the account ana", "login", "ana-gmail")
	ls := accounts()
	if len(ls) != 2 || ls[0].Name != "ana" || ls[1].Name != "account-2" || !there(filepath.Join(ls[1].Dir, "out")) {
		t.Error("a folder that was there stays, but signed out:", ls)
	}
	refuses(t, "no account is called", "login", "work")
}

// A new folder never takes the id of an account that is gone, as its tasks still name it.
func TestNewID(t *testing.T) {
	_, dir := world(t, "a")
	save("usage.json", map[string]Usage{"account-2": {}})
	os.MkdirAll(dir("account-3"), 0o700)
	says(t, "login")
	if id := accounts()[1].ID; id != "account-4" {
		t.Error(id)
	}
}

func TestSetupAsksOnce(t *testing.T) {
	_, dir := world(t)
	root := os.Getenv("HOME")
	os.MkdirAll(filepath.Join(root, ".claude"), 0o700)
	signed(root, "ana@acme.example")
	answer := func(s string) string {
		t.Helper()
		keys = bufio.NewReader(strings.NewReader(s))
		out, was := filepath.Join(root, "out"), os.Stdout
		defer func() { os.Stdout = was }()
		os.Stdout, _ = os.Create(out)
		if !known(true) {
			t.Error("there is an account")
		}
		b, _ := os.ReadFile(out)
		return string(b)
	}
	if s := answer("\n"); strings.Contains(s, "account") || !strings.Contains(s, "as ana@acme.example.") || len(config().Logins) != 1 {
		t.Error("one account is no reason to talk of accounts:", s)
	}
	t.Setenv("FAKE_EMAIL", "ana@gmail.example")
	if s := answer("add\nwhat?\nrename 3 x\nrename 2 At Home\n\n"); !strings.Contains(s, "2  ana-gmail ") || !strings.Contains(s, "2  At Home ") || strings.Contains(s, "main") || strings.Contains(s, dir("")) {
		t.Error(s)
	}
	if ls := accounts(); len(ls) != 2 || ls[0].Name != "ana-acme" || ls[1].Name != "At Home" {
		t.Error(ls)
	}
	if s := answer("2\n"); !strings.Contains(s, "2  At Home ") || len(config().Logins) != 1 || config().Logins[0].Label != "At Home" {
		t.Error("the name stays when setup runs again:", s, config().Logins)
	}
}

// Files as the first Colony wrote them, with a login called main and one called team.
func TestOldFiles(t *testing.T) {
	repo, dir := world(t, "team")
	root := os.Getenv("HOME")
	os.MkdirAll(filepath.Join(root, ".claude"), 0o700)
	put(filepath.Join(root, ".claude"), "usage", uses(32, 50, 72*time.Hour))
	signed(root, "ana@acme.example")
	signed(dir("team"), "bo@acme.example")
	put(home(), "config.json", `{"logins":[{"name":"main"},{"name":"team","dir":"`+dir("team")+`"}],"most":2,"model":"opus","mode":"auto"}`)
	put(home(), "last.json", `{"`+repo+`":"team"}`)
	now := time.Now().Format(time.RFC3339)
	put(home(), "usage.json", `{"main":{"five":61,"week":90,"read":"`+now+`","asked":"`+now+`"},"team":{"five":42,"week":80,"read":"`+now+`","asked":"`+now+`"}}`)
	base, _ := git(repo, "rev-parse", "HEAD")
	old := func(id, state, login string) string {
		return `{"ID":"` + id + `","Task":"Add a line","Repo":"` + repo + `","Branch":"colony/` + id + `","Base":"` + base + `","Asked":{"On":"here","Login":"` + login +
			`","Model":""},"Where":"here","Login":"` + login + `","State":"` + state + `","Started":"` + now + `","Ended":"` + now + `","Tried":["main","` + login + `"]}`
	}
	os.MkdirAll(home("jobs"), 0o700)
	put(home("jobs"), "one.json", old("one", "done", "main"))
	put(home("jobs"), "two.json", old("two", "running", "team")) // its colony ended in the middle
	put(home(), "history.jsonl", old("one", "done", "main")+"\n"+old("gone", "done", "left")+"\n")

	if ls := logins(time.Hour); ls[0].Five != 61 || ls[1].Five != 42 {
		t.Error("the numbers are lost:", ls)
	}
	if s := says(t, "jobs"); !strings.Contains(s, " ana ") || !strings.Contains(s, " bo ") || strings.Contains(s, "main") || strings.Contains(s, "team") {
		t.Error(s)
	}
	if s := says(t, "stats"); !strings.Contains(s, "\nana ") || !strings.Contains(s, "\nleft ") || strings.Contains(s, "main") {
		t.Error(s)
	}
	if s := says(t, "stats", "one"); !strings.Contains(s, "account    ana, then ana\n") {
		t.Error(s)
	}
	if s := says(t, "-c"); !strings.HasPrefix(s, "login .claude-team\n") || !strings.Contains(s, "account bo,") {
		t.Error("the last chat was there:", s)
	}
	if s := says(t, "again", "two"); !strings.Contains(s, "account bo)") {
		t.Error("the task was given to that account:", s)
	}
	put(root, ".claude.json", "{broken")
	if s := says(t, "where"); !strings.Contains(s, "first account") {
		t.Error(s)
	}
}

// The names of another computer are known only there. An older Colony sends an id, and nobody sends an email.
func TestAccountOfOtherComputer(t *testing.T) {
	world(t, "a")
	s := other(t)
	signed(s.home, "kim@acme.example")
	for _, who := range []string{"kim", "main"} {
		o := options{On: "studio", Login: who}
		if err := o.account(); err != nil || o.Login != who {
			t.Error(o, err)
		}
		must(t, "Add a line", o)
	}
	if strings.Contains(s.read("said"), "Refused") || !strings.Contains(s.read("said"), "account kim") {
		t.Error(s.read("said"))
	}
	refuses(t, "sends no email", "run", "--on", "studio", "--account", "kim@acme.example", "Add a line")
}
