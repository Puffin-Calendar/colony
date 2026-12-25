package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var noon = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

const said = `You are currently using your subscription to power your Claude Code usage

Current session: 32%% used · 3h 53m of 5h · resets Dec 24 at 9:50pm (America/Los_Angeles)
Current week (all models): %d%% used · day 4 of 7 · resets Dec 28 at 11am (America/Los_Angeles)
Current week (Fable): 0%% used · resets Dec 28 at 11am (America/Los_Angeles)
`

func TestUsage(t *testing.T) {
	u, ok := usage(fmt.Sprintf(said, 49), noon)
	if !ok || u.Five != 68 || u.Week != 51 {
		t.Fatal(u, ok)
	}
	if w := time.Date(2026, 12, 25, 5, 50, 0, 0, time.UTC); !u.FiveReset.Equal(w) {
		t.Error("five hours reset at", u.FiveReset.UTC())
	}
	if w := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC); !u.WeekReset.Equal(w) {
		t.Error("week resets at", u.WeekReset.UTC())
	}
	if _, ok := usage("Usage: 0 input, 0 output", noon); ok {
		t.Error("a login that is not signed in has no usage")
	}
	if y := when("Jan 2 at 3pm", "UTC", time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)).Year(); y != 2027 {
		t.Error("over the turn of the year:", y)
	}
}

func login(name string, five, week float64, days int) Login {
	return Login{Name: name, Usage: Usage{Five: five, Week: week, FiveReset: noon.Add(time.Hour), WeekReset: noon.AddDate(0, 0, days), Read: noon}}
}

func TestRank(t *testing.T) {
	refused, unread := login("refused", 99, 99, 1), login("unread", 99, 99, 1)
	refused.Refused, unread.Read = noon.Add(time.Hour), time.Time{}
	ls := []Login{login("week", 90, 50, 6), login("soon", 90, 50, 1), login("used", 9, 90, 1), refused, unread}
	on := map[string]int{}
	var got []string
	for range 7 {
		l := rank(ls, on, noon)[0].Name
		on[l]++
		got = append(got, l)
	}
	if on["used"]+on["refused"]+on["unread"] > 0 {
		t.Error("work for a login without room:", got)
	}
	if got[0] != "soon" || on["soon"] <= on["week"] || on["week"] == 0 {
		t.Error("what resets first should get most, but not all:", got)
	}
	if r := login("used", 0, 90, 1).room(0, noon.Add(2*time.Hour)); r == 0 {
		t.Error("after the reset a login has room again")
	}
}

// world is a project on a made-up GitHub, with logins and one other computer.
func world(t *testing.T, names ...string) (repo string, dir func(login string) string) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	bin, _ := filepath.Abs("testdata/bin")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", root)
	t.Setenv("COLONY_DIR", filepath.Join(root, "colony"))
	t.Setenv("OTHER_HOME", filepath.Join(root, "studio"))
	t.Setenv("FAKE_GITHUB", filepath.Join(root, "github.git"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	dir = func(l string) string { return filepath.Join(root, ".claude-"+l) }
	os.MkdirAll(filepath.Join(root, "studio", ".local"), 0o700)
	os.Symlink(bin, filepath.Join(root, "studio", ".local", "bin"))
	c := Config{Most: 2, Computers: []Place{{Name: "studio", At: "me@studio", Root: filepath.Join(root, "studio", "colony")}}}
	for _, n := range names {
		os.MkdirAll(dir(n), 0o700)
		os.MkdirAll(filepath.Join(root, "studio", ".claude-"+n), 0o700)
		os.WriteFile(filepath.Join(dir(n), "usage"), fmt.Appendf(nil, said, 50), 0o600)
		c.Logins = append(c.Logins, Login{Name: n, Dir: dir(n)})
	}
	save("config.json", c)
	repo = filepath.Join(root, "shop")
	sh := exec.Command("sh", "-ec", `
		git config --global user.name t; git config --global user.email t@t; git config --global init.defaultBranch main
		git init -q --bare "$FAKE_GITHUB"; git init -q shop; cd shop
		git remote add origin https://github.com/x/shop.git; git config url."$FAKE_GITHUB".insteadOf https://github.com/x/shop.git
		echo hi > a.txt; git add .; git commit -qm one`)
	sh.Dir = root
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	t.Chdir(repo)
	return repo, dir
}

func must(t *testing.T, o options) (*Job, string) {
	t.Helper()
	var out bytes.Buffer
	j, err := run("Add a line", o, &out)
	if err != nil {
		t.Fatal(err, out.String())
	}
	if s, _ := git(j.Repo, "worktree", "list"); strings.Contains(s, "\n") {
		t.Error("a copy was left behind:", s)
	}
	if left, _ := filepath.Glob(home("work", "*")); len(left) > 0 {
		t.Error("something was left behind:", left)
	}
	return j, out.String()
}

func show(t *testing.T, j *Job, file string) string {
	s, _ := git(j.Repo, "show", j.Branch+":"+file)
	return s
}

func TestHere(t *testing.T) {
	repo, _ := world(t, "a")
	os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new"), 0o600)
	j, out := must(t, options{on: "here"})
	if show(t, j, "who.txt") != ".claude-a" || j.Answer != "did it" || !strings.Contains(out, "without 1 changed files") {
		t.Error(j, out)
	}
	if s, _ := git(repo, "status", "--porcelain"); s != "?? b.txt" {
		t.Error("the person's own files changed:", s)
	}
}

func TestNothingChanged(t *testing.T) {
	repo, _ := world(t, "a")
	run("Look. Change no file.", options{on: "here"}, new(bytes.Buffer))
	if s, _ := git(repo, "branch", "--list", "colony/*"); s != "" {
		t.Error("an empty branch stayed:", s)
	}
}

func TestNextLogin(t *testing.T) {
	_, dir := world(t, "a", "b")
	os.WriteFile(filepath.Join(dir("a"), "limit"), nil, 0o600)
	os.WriteFile(filepath.Join(dir("b"), "usage"), fmt.Appendf(nil, said, 80), 0o600) // a comes first
	j, out := must(t, options{on: "here"})
	if j.Login != "b" || show(t, j, "who.txt") != ".claude-a\n.claude-b\nagain" {
		t.Error("b should go on from what a wrote:", show(t, j, "who.txt"), out)
	}
	if j, _ = must(t, options{on: "here"}); j.Login != "b" || strings.Contains(show(t, j, "who.txt"), "claude-a") {
		t.Error("a was refused and still got work")
	}
	if _, err := run("x", options{on: "here", login: "a"}, new(bytes.Buffer)); err == nil {
		t.Error("a has no room, and that should be said")
	}
}

func TestSpread(t *testing.T) {
	world(t, "a", "b", "c")
	t.Setenv("FAKE_WORK", "1")
	var wait sync.WaitGroup
	var lock sync.Mutex
	on := map[string]int{}
	for range 6 {
		wait.Go(func() {
			j, err := run("Add a line", options{on: "studio"}, new(bytes.Buffer))
			if err != nil {
				t.Error(err)
			}
			lock.Lock()
			on[j.Login]++
			lock.Unlock()
		})
	}
	wait.Wait()
	if on["a"] != 2 || on["b"] != 2 || on["c"] != 2 {
		t.Error("six tasks on three equal logins:", on)
	}
}

func TestOtherComputer(t *testing.T) {
	world(t, "a")
	j, _ := must(t, options{on: "studio"})
	if show(t, j, "who.txt") != ".claude-a" || j.Where != "studio" {
		t.Error(j)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("OTHER_HOME"), "colony", "work", "*", "tree")); len(left) > 0 {
		t.Error("a copy was left there:", left)
	}
	if _, err := run("x", options{on: "nowhere"}, new(bytes.Buffer)); err == nil {
		t.Error("there is no such computer")
	}
	if p := freest([]Place{{Name: "off", At: "me@off"}}, nil); p.Name != "here" {
		t.Error("a computer that does not answer got the work")
	}
}

func TestCloud(t *testing.T) {
	_, dir := world(t, "a", "b")
	look = 200 * time.Millisecond
	os.WriteFile(filepath.Join(dir("a"), "untrusted"), nil, 0o600)
	os.WriteFile(filepath.Join(dir("b"), "usage"), fmt.Appendf(nil, said, 80), 0o600)
	j, out := must(t, options{})
	if j.Where != "cloud" || j.Login != "b" || j.Answer != "the cloud did it" || !strings.Contains(out, "you trust this project") {
		t.Error(j, out)
	}
	if s, _ := git(j.Repo, "log", "--format=%s", j.Branch); s != "step\none" {
		t.Error("the branch should hold the work and not the mark:", s)
	}
	j.drop()
	if s, _ := git(j.Repo, "ls-remote", "origin", "colony/*"); s != "" {
		t.Error("the branch stayed on GitHub:", s)
	}
}

func TestCloudRunsOut(t *testing.T) {
	_, dir := world(t, "a", "b")
	look, patience = 200*time.Millisecond, 8*time.Second
	defer func() { patience = 20 * time.Minute }()
	os.WriteFile(filepath.Join(dir("a"), "dies"), nil, 0o600)
	os.WriteFile(filepath.Join(dir("b"), "usage"), fmt.Appendf(nil, said, 80), 0o600)
	fresh = 0
	defer func() { fresh = time.Minute }()
	j, out := must(t, options{})
	if j.Login != "b" || !strings.HasSuffix(j.Branch, "-2") || len(strings.Split(show(t, j, "cloud.txt"), "\n")) != 2 {
		t.Error("b should go on from what a pushed:", j, out)
	}
}

func TestLeft(t *testing.T) {
	world(t, "a")
	(&Job{ID: "x", State: "running", Login: "a"}).save()
	if j, _ := find("x"); j.State != "left" {
		t.Error("nobody holds this task, but it is", j.State)
	}
	if on, _ := running(); on["a"] != 0 {
		t.Error("a task that has ended still counts")
	}
}
