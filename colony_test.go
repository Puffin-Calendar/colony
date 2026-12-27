package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMain lets a test start this program as colony itself, to stop it from outside.
func TestMain(m *testing.M) {
	if os.Getenv("COLONY_AS_PROGRAM") != "" {
		stale = 3 * time.Second
		look, near, far = 200*time.Millisecond, 200*time.Millisecond, 500*time.Millisecond
		main()
		return
	}
	os.Exit(m.Run())
}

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
	if s := (Login{ID: "a", Usage: Usage{Five: 40, Week: 100, Read: time.Now()}}).String(); !strings.HasSuffix(s, "five hours  40% left   week 100% left") {
		t.Error("there is no end to show when none was named:", s)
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
	for _, s := range []string{"Jan 2, 2027 at 2am", "Jan 2, 2027 at 2:00am"} { // so Claude Code names a day of another year
		if at := when(s, "America/Los_Angeles", noon); !at.Equal(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)) {
			t.Errorf("%s is read as %v", s, at)
		}
	}
	old := Login{ID: "a", Usage: Usage{Five: 40, Week: 90, Read: noon, Asked: noon.Add(time.Hour)}}
	if s := old.String(); !strings.Contains(s, "has not answered since") {
		t.Error("old numbers should say that they are old:", s)
	}
}

func login(name string, five, week float64, days int) Login {
	return Login{ID: name, Usage: Usage{Five: five, Week: week, FiveReset: noon.Add(time.Hour), WeekReset: noon.AddDate(0, 0, days), Read: noon}}
}

func TestRank(t *testing.T) {
	refused, unread := login("refused", 99, 99, 1), login("unread", 99, 99, 1)
	refused.Refused, unread.Read = noon.Add(time.Hour), time.Time{}
	ls := []Login{login("week", 90, 50, 6), login("soon", 90, 50, 1), login("used", 0, 90, 1), refused, unread}
	on := map[string]int{}
	var got []string
	for range 7 {
		l := rank(ls, on, noon)[0].ID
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

func TestKeep(t *testing.T) {
	mine, other := login("mine", 90, 10, 1), login("other", 90, 1, 6)
	if got := rank([]Login{mine, other}, nil, noon); len(got) != 2 || got[0].ID != "mine" {
		t.Error("nobody asked to keep anything:", got)
	}
	mine.Keep = 10
	if got := rank([]Login{mine, other}, nil, noon); len(got) != 1 || got[0].ID != "other" {
		t.Error("a task took what is kept, or could not use up the other one:", got)
	}
	if got := rank(whole([]Login{mine, other}), nil, noon); len(got) != 2 || mine.Keep != 10 {
		t.Error("the person allowed it:", got)
	}
	if mine.Week = 11; mine.room(0, noon) == 0 || !mine.back(noon).IsZero() {
		t.Error("there is still room")
	}
	if mine.Five = 10; mine.room(0, noon) > 0 || mine.back(noon) != mine.FiveReset {
		t.Error("the five hours are kept too")
	}
}

func TestDry(t *testing.T) {
	hours := func(at time.Time) float64 { return at.Sub(noon).Hours() }
	// Half of the week took half of a week, so it just lasts. With a part kept it does not.
	one := login("one", 90, 50, 3)
	one.WeekReset = noon.Add(84 * time.Hour)
	if at, _ := dry([]Login{one}, noon); !at.IsZero() {
		t.Error("it lasts:", at)
	}
	one.Keep = 25
	if at, again := dry([]Login{one}, noon); hours(at) != 42 || again != one.WeekReset {
		t.Error("25% at 50% in 84 hours take 42:", hours(at), again)
	}
	// 80% in two days are 40 a day: 20 + 70 last for 2.25 days, and the next week begins after 4.
	a, b := login("a", 90, 20, 5), login("b", 90, 70, 4)
	b.Week = 100
	if at, again := dry([]Login{a, b}, noon); hours(at) != 72 || again != b.WeekReset {
		t.Error("120% at 40% a day:", hours(at), again)
	}
	// One that is new before the others are used up helps.
	if b.WeekReset = noon.AddDate(0, 0, 1); !func() time.Time { at, _ := dry([]Login{a, b}, noon); return at }().Equal(noon.AddDate(0, 0, 4)) {
		t.Error("40 a day, 80 left after a day, and 100 more")
	}
	unread := login("unread", 0, 0, 1)
	unread.Read = time.Time{}
	if at, _ := dry([]Login{unread}, noon); !at.IsZero() || warning(nil, noon) != "" {
		t.Error("nothing is known, so nothing is said")
	}
	if at, _ := dry([]Login{login("empty", 90, 0, 2)}, noon); hours(at) != 0 {
		t.Error("it is used up now:", hours(at))
	}
}

// What is kept holds also for a task that is at work, until the person allows more.
func TestKeepWhileATaskRuns(t *testing.T) {
	_, dir := world(t, "a", "b")
	fast(t)
	put(dir("a"), "usage", uses(32, 50, 24*time.Hour)) // a comes first
	put(dir("a"), "low", "")
	says(t, "keep", "a", "10%")
	j, out := must(t, "Add a line", options{On: "here"})
	if j.Login != "b" || !strings.Contains(out, "10% left that you keep") || j.Spent.Cost < 0.3 {
		t.Error("b should go on, and what a used should count:", j.Login, j.Spent, out)
	}
	os.Remove(filepath.Join(dir("a"), "low"))
	put(dir("a"), "usage", uses(32, 90, 24*time.Hour))
	put(dir("b"), "usage", uses(32, 100, 24*time.Hour))
	logins(0)
	if _, err := run("Add a line", options{On: "here"}, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "--use-kept") {
		t.Error("nobody allowed it:", err)
	}
	if j, _ := must(t, "Add a line", options{On: "here", Kept: true}); j.Login != "a" {
		t.Error("the person allowed it:", j.Login)
	}
	if out, err := colony().CombinedOutput(); err == nil || !strings.Contains(string(out), "nothing opened") {
		t.Error("a chat needs a yes too:", string(out))
	}
	if s := says(t, "where"); !strings.Contains(s, "keeps 10%") || !strings.Contains(s, "At this week's pace") {
		t.Error(s)
	}
	says(t, "keep", "a", "0")
	if s := says(t); !strings.HasPrefix(s, "login .claude-a\n") || !strings.Contains(s, "ask what can wait") {
		t.Error("nothing is kept any more:", s)
	}
	for _, n := range []string{"", "x", "-1", "100", "NaN"} {
		if out, err := colony("keep", "a", n).CombinedOutput(); err == nil {
			t.Error("not a percent:", n, string(out))
		}
	}
}

func TestKeepInTheCloud(t *testing.T) {
	_, dir := world(t, "a", "b")
	fast(t)
	put(dir("a"), "usage", uses(32, 50, 24*time.Hour))
	put(dir("a"), "mute", "")
	says(t, "keep", "a", "10")
	time.AfterFunc(2*time.Second, func() { put(dir("a"), "usage", uses(32, 91, 24*time.Hour)) })
	j, out := must(t, "Add a line", options{})
	if told, _ := os.ReadFile(filepath.Join(dir("a"), "told")); j.Login != "b" || !strings.HasSuffix(j.Branch, "-2") || !strings.Contains(string(told), "Stop here") {
		t.Error("a should be told to stop, and b go on:", j.Login, j.Branch, string(told), out)
	}
}

func TestSettings(t *testing.T) {
	world(t, "a")
	var wait sync.WaitGroup
	for i := range 20 {
		wait.Go(func() {
			settings(func(c *Config) { c.Logins = append(c.Logins, Login{ID: fmt.Sprint("x", i)}) })
		})
	}
	wait.Wait()
	if n := len(config().Logins); n != 21 {
		t.Error("changes at the same moment were lost:", n)
	}
	put(home(), "config.json", "{broken")
	if settings(func(c *Config) { c.Model = "x" }) == nil {
		t.Error("nobody was told that the settings cannot be read")
	}
	if out, err := colony("where").CombinedOutput(); err == nil || !strings.Contains(string(out), "config.json") {
		t.Error("it should name the broken file:", string(out))
	}
	if b, _ := os.ReadFile(home("config.json")); string(b) != "{broken" {
		t.Error("what the person wrote is gone:", string(b))
	}
}

// uses is what Claude Code says of a login: how much of its two windows is used, and when they end.
func uses(five, week int, left time.Duration) string {
	end := time.Now().Add(left).UTC().Format("Jan 2 at 3:04pm")
	return fmt.Sprintf("Current session: %d%% used · resets %s (UTC)\nCurrent week (all models): %d%% used · resets %s (UTC)\n", five, end, week, end)
}

func put(dir, name, text string) { os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600) }

// world is a project on a made-up GitHub, with logins, and an empty home folder for another computer.
func world(t *testing.T, names ...string) (repo string, dir func(login string) string) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	bin, _ := filepath.Abs("testdata/bin")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", root)
	t.Setenv("COLONY_DIR", filepath.Join(root, "colony"))
	t.Setenv("FAKE_GITHUB", filepath.Join(root, "github.git"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	dir = func(l string) string { return filepath.Join(root, ".claude-"+l) }
	os.MkdirAll(filepath.Join(root, "studio", ".claude"), 0o700)
	put(filepath.Join(root, "studio", ".claude"), "usage", uses(32, 50, 72*time.Hour))
	c := Config{Most: 2}
	for _, n := range names {
		os.MkdirAll(dir(n), 0o700)
		put(dir(n), "usage", uses(32, 50, 72*time.Hour))
		put(dir(n), ".claude.json", "{}")
		c.Logins = append(c.Logins, Login{ID: n, Dir: dir(n)})
	}
	save("config.json", c)
	repo = filepath.Join(root, "shop")
	sh := exec.Command("sh", "-ec", `
		git config --global user.name t; git config --global user.email t@t; git config --global init.defaultBranch main
		git init -q --bare "$FAKE_GITHUB"; git init -q shop; cd shop
		git remote add origin https://github.com/x/shop.git
		for c in gitconfig studio/gitconfig; do git config -f ../$c url."$FAKE_GITHUB".insteadOf https://github.com/x/shop.git; done
		echo hi > a.txt; git add .; git commit -qm one
		printf '#!/bin/sh\nexit 1\n' | tee .git/hooks/pre-push > .git/hooks/pre-commit; chmod +x .git/hooks/pre-*`)
	sh.Dir = root
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	t.Chdir(repo)
	return repo, dir
}

func must(t *testing.T, task string, o options) (*Job, string) {
	t.Helper()
	var out bytes.Buffer
	j, err := run(task, o, &out)
	if err != nil {
		t.Fatal(err, out.String())
	}
	tidy(t, j)
	return j, out.String()
}

// tidy checks that nothing but the branch is left of a task.
func tidy(t *testing.T, j *Job) {
	t.Helper()
	if s, _ := git(j.Repo, "worktree", "list"); strings.Contains(s, "\n") {
		t.Error("a copy was left behind:", s)
	}
	if left, _ := filepath.Glob(home("work", "*")); len(left) > 0 {
		t.Error("something was left behind:", left)
	}
}

func show(t *testing.T, j *Job, file string) string {
	s, _ := git(j.Repo, "show", j.Branch+":"+file)
	return s
}

func TestHere(t *testing.T) {
	repo, _ := world(t, "a")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	put(repo, "b.txt", "new")
	j, out := must(t, "Add a line", options{On: "here"})
	if show(t, j, "who.txt") != ".claude-a" || j.Answer != "did it" || !strings.Contains(out, "without 1 changed files") {
		t.Error(j, out)
	}
	if s, _ := git(repo, "status", "--porcelain"); s != "?? b.txt" {
		t.Error("the person's own files changed:", s)
	}
}

func TestNothingChanged(t *testing.T) {
	repo, _ := world(t, "a")
	must(t, "Look. Change no file.", options{On: "here"})
	if s, _ := git(repo, "branch", "--list", "colony/*"); s != "" {
		t.Error("an empty branch stayed:", s)
	}
}

func TestPackages(t *testing.T) {
	repo, _ := world(t, "a")
	sh := exec.Command("sh", "-ec", `mkdir -p node_modules web/node_modules .venv; touch node_modules/x web/node_modules/x .venv/x web/w
		printf 'node_modules\n.venv\n' > .gitignore; git add .; git commit -qnm two`)
	sh.Dir = repo
	sh.Run()
	j, _ := must(t, "List the packages", options{On: "here"})
	if s := show(t, j, "packages.txt"); s != "node_modules\nweb/node_modules" {
		t.Errorf("a copy should have the node packages and no Python environment: %q", s)
	}
}

// Whatever a task does with git, its work comes home or its copy stays.
func TestNoWorkIsLost(t *testing.T) {
	repo, _ := world(t, "a")
	git(repo, "config", "status.showUntrackedFiles", "no")
	for _, task := range []string{"Add a line", "Leave the branch", "Make a branch"} {
		j, _ := must(t, task, options{On: "here"})
		if show(t, j, "who.txt") != ".claude-a" {
			t.Errorf("%s: the work is not on %s", task, j.Branch)
		}
	}
	git(repo, "config", "--unset", "status.showUntrackedFiles")

	if _, err := run("Change both", options{On: "here"}, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "its copy stays in") {
		t.Error("two lines of work, and nobody was told:", err)
	}

	var out bytes.Buffer
	j, err := run("Break git", options{On: "here"}, &out)
	if err == nil || !strings.Contains(err.Error(), "its copy stays in") || !strings.Contains(out.String(), "did it") {
		t.Fatal("the work could not be committed, and nobody was told:", err, out.String())
	}
	if j.drop() == nil {
		t.Error("drop removed work that is not committed")
	}
	lock, _ := git(j.tree(), "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	os.Remove(lock)
	if j, err = find(j.ID); err != nil || j.do(new(bytes.Buffer)) != nil || show(t, j, "who.txt") != ".claude-a\n.claude-a\nagain" {
		t.Error("the task should go on from its copy:", err, show(t, j, "who.txt"))
	}
}

// Git 2.54 lost work when many tasks fetched and committed at once: each of them started its housekeeping.
func TestTasksLeaveGitAlone(t *testing.T) {
	repo, _ := world(t, "a")
	trace := filepath.Join(filepath.Dir(repo), "trace")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	starts := func(command string) (n int) {
		b, _ := os.ReadFile(trace)
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `"event":"start"`) && strings.Contains(l, `"`+command+`"`) {
				n++
			}
		}
		return n
	}
	var wait sync.WaitGroup
	for range 20 {
		wait.Go(func() { (&Job{Repo: repo, Branch: "colony/x"}).came() })
	}
	wait.Wait()
	if n := starts("fetch"); n != 1 {
		t.Errorf("20 tasks that look at the same moment need one fetch, not %d", n)
	}
	if there(filepath.Join(repo, ".git", "FETCH_HEAD")) {
		t.Error("a git pull of the person could take the work of tasks for its own")
	}
	must(t, "Add a line", options{On: "here"})       // Colony commits it
	must(t, "Leave the branch", options{On: "here"}) // it commits by itself
	if n := starts("commit"); n != 2 || starts("maintenance")+starts("gc") > 0 {
		t.Errorf("after %d commits git began to tidy up", n)
	}
}

func TestNextLogin(t *testing.T) {
	_, dir := world(t, "a", "b")
	put(dir("a"), "limit", "")
	put(dir("b"), "usage", uses(32, 80, 72*time.Hour)) // a comes first
	j, out := must(t, "Add a line", options{On: "here"})
	if j.Login != "b" || show(t, j, "who.txt") != ".claude-a\n.claude-b\nagain" {
		t.Error("b should go on from what a wrote:", show(t, j, "who.txt"), out)
	}
	if j, _ = must(t, "Add a line", options{On: "here"}); j.Login != "b" || strings.Contains(show(t, j, "who.txt"), "claude-a") {
		t.Error("a was refused and still got work")
	}
	if _, err := run("x", options{On: "here", Login: "a"}, new(bytes.Buffer)); err == nil {
		t.Error("a has no room, and that should be said")
	}
}

func TestSpread(t *testing.T) {
	world(t, "a", "b", "c")
	defer func(n int) { slots = n }(slots)
	slots = 6
	t.Setenv("FAKE_WORK", "1")
	var wait sync.WaitGroup
	var lock sync.Mutex
	on := map[string]int{}
	for range 6 {
		wait.Go(func() {
			j, err := run("Add a line", options{On: "here"}, new(bytes.Buffer))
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

// Tasks that run out together must not wait for each other's place.
func TestAllRunOut(t *testing.T) {
	_, dir := world(t, "a", "b")
	defer func(n int) { slots = n }(slots)
	slots = 2
	t.Setenv("FAKE_WORK", "1")
	put(dir("a"), "limit", "")
	put(dir("b"), "usage", uses(32, 88, 72*time.Hour))
	var wait sync.WaitGroup
	for range 2 {
		wait.Go(func() {
			if j, err := run("Add a line", options{On: "here"}, new(bytes.Buffer)); err != nil || j.Login != "b" {
				t.Error(err)
			}
		})
	}
	wait.Wait()
}

// A task that has begun waits for the next five hours of its login, also after somebody began it again. A new one does not.
func TestWaitsForRoom(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	margin = time.Second
	until := time.Now().Add(3 * time.Second)
	put(dir("a"), "limit", fmt.Sprint(until.Unix()))
	j, out := must(t, "Add a line", options{On: "here"})
	if s := show(t, j, "who.txt"); s != ".claude-a\n.claude-a\nagain" || !strings.Contains(out, "waits until") {
		t.Error("it should go on where it stood:", s, out)
	}
	if time.Since(until) < 0 {
		t.Error("it went on before the limit was over")
	}

	Login{ID: "a"}.refuse(time.Now().Add(-time.Hour))
	put(dir("a"), "limit", "")
	j, err := run("Add a line", options{On: "here"}, new(bytes.Buffer))
	if err == nil || j.State != "failed" {
		t.Fatal("this limit is far away:", j, err)
	}
	os.Remove(filepath.Join(dir("a"), "limit"))
	Login{ID: "a"}.refuse(time.Now().Add(2 * time.Second))
	if err := j.do(new(bytes.Buffer)); err != nil {
		t.Error("it has begun, so it should wait:", err)
	}

	Login{ID: "a"}.refuse(time.Now().Add(time.Hour))
	if _, err := run("Add a line", options{On: "here"}, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "no account has room") {
		t.Error("nothing has begun, so the person should hear it now:", err)
	}
}

func fast(t *testing.T) {
	a, b, c, d, e := look, patience, silence, fresh, margin
	look, patience, silence, fresh, margin = 200*time.Millisecond, 8*time.Second, time.Second, 0, 0
	t.Cleanup(func() { look, patience, silence, fresh, margin = a, b, c, d, e })
}

func onGitHub(j *Job) string {
	s, _ := git(j.Repo, "ls-remote", "origin", "refs/heads/colony/*")
	return s
}

func TestCloud(t *testing.T) {
	_, dir := world(t, "a", "b", "c")
	fast(t)
	put(dir("a"), "closed", "")
	put(dir("b"), "usage", uses(32, 80, 72*time.Hour))
	put(dir("c"), "usage", uses(32, 88, 72*time.Hour))
	j, out := must(t, "Add a line", options{})
	if j.Where != "cloud" || j.Login != "b" || j.Answer != "the cloud did it" || !strings.Contains(out, "the cloud is closed") {
		t.Error(j, out)
	}
	if s, _ := git(j.Repo, "log", "--format=%s", j.Branch); s != "step\none" {
		t.Error("the branch should hold the work and not the mark:", s)
	}

	if s, _ := git(j.Repo, "worktree", "list"); strings.Contains(s, "\n") || there(home("work", j.ID)) {
		t.Error("the place from which the cloud started is still there:", s)
	}

	// Somebody has the branch open and asks for it again.
	git(j.Repo, "checkout", "-q", j.Branch)
	j.State = "left"
	if err := j.do(new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "cannot follow") {
		t.Error("git cannot move an open branch, and nobody was told:", err)
	}
	git(j.Repo, "checkout", "-q", "main")
	if err := j.do(new(bytes.Buffer)); err != nil {
		t.Error("the answer was there already:", err)
	}
	if err := j.drop(); err != nil || onGitHub(j) != "" {
		t.Error("the branch stayed on GitHub:", err, onGitHub(j))
	}

	put(dir("c"), "one", "")
	if j, _ = must(t, "Add a line", options{Login: "c"}); show(t, j, "cloud.txt") != j.Branch {
		t.Error("the work was in the last commit, and is gone")
	}

	put(dir("c"), "forgets", "") // so nothing comes for a while
	if _, err := git(j.Repo, "commit", "-q", "--no-verify", "--allow-empty", "-m", mark, "-m", "what another task said"); err != nil {
		t.Fatal(err)
	}
	if j, _ = must(t, "Add a line", options{Login: "c"}); j.Answer != "the cloud did it" {
		t.Error("it began where another task ended, and took that end for its own:", j.Answer)
	}
}

func TestCloudForgets(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	put(dir("a"), "forgets", "")
	if j, _ := must(t, "Add a line", options{}); j.Answer != "the cloud did it" {
		t.Error(j)
	}
	b, _ := os.ReadFile(filepath.Join(dir("a"), "told"))
	if s := string(b); strings.Count(s, "\n") != 1 || !strings.Contains(s, mark) {
		t.Errorf("one message should ask for the end, not %q", s)
	}
}

func TestTellSaysWhatFailed(t *testing.T) {
	_, dir := world(t, "a")
	j := &Job{Login: "a", URL: "https://claude.ai/code/session_a"}
	if err := j.tell("go on"); err != nil {
		t.Error(err)
	}
	put(dir("a"), "deaf", "")
	if err := j.tell("go on"); err == nil || !strings.HasSuffix(err.Error(), "gave no answer") {
		t.Error(err)
	}
}

// A session that says nothing more, whatever anybody tells it, gives its place to a new one.
func TestCloudStuck(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	put(dir("a"), "stuck", "")
	j, out := must(t, "Add a line", options{})
	if j.Answer != "the cloud did it" || !strings.HasSuffix(j.Branch, "-2") || !strings.Contains(out, "has pushed nothing") {
		t.Error(j, out)
	}
	b, _ := os.ReadFile(filepath.Join(dir("a"), "told"))
	if n := strings.Count(string(b), "\n"); n < 2 {
		t.Error("it may stand at a limit that is over, so it should hear more than once, not", n)
	}

	patience = 3 * time.Second
	put(dir("a"), "mute", "")
	j, err := run("Add a line", options{}, new(bytes.Buffer))
	if err == nil || j.State != "left" || !strings.HasSuffix(j.Branch, "-2") || strings.HasSuffix(j.Branch, "-2-2") || !strings.Contains(err.Error(), "can go on") {
		t.Error("two silent sessions are enough:", j, err)
	}
}

// What a session does after it was given up is nobody's rubbish, whatever became of the last branch.
func TestCloudLate(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	patience = 4 * time.Second
	sh := func(line, branch string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", line, "sh", branch).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	const gone = `git -C "$FAKE_GITHUB" update-ref -d refs/heads/"$1"` // as when somebody deletes a branch on the page
	for _, merged := range []bool{false, true} {
		put(dir("a"), "stuck", "")
		j, _ := must(t, "Add a line", options{})
		first := strings.TrimSuffix(j.Branch, "-2")
		sh(`git fetch -q origin; git checkout -q --detach origin/"$1"
			git commit -q --no-verify --allow-empty -m "Still here"; git push -q --no-verify origin HEAD:refs/heads/"$1"`, first)
		if s, err := j.late(); s != "" || err != nil {
			t.Error("there is nothing in it:", s, err)
		}
		sh(`echo late > late.txt; git add .; git commit -q --no-verify -m late
			git push -q --no-verify origin HEAD:refs/heads/"$1"; git checkout -q main`, first)
		if merged {
			sh(gone+`; git fetch -q --prune origin; git branch -q -D "$1"`, j.Branch)
		}
		if err := j.drop(); err == nil || !strings.Contains(err.Error(), first) || !strings.Contains(onGitHub(j), "heads/"+first) {
			t.Error("work is gone, or nobody hears of it:", err, onGitHub(j))
		}
		sh(gone, first)
		if err := j.drop(); err != nil || onGitHub(j) != "" {
			t.Error("now it may go:", err, onGitHub(j))
		}
	}
}

// With no other login, a session at its limit is waited for and woken, and no second one does the work again.
func TestCloudRests(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	put(dir("a"), "rests", uses(100, 49, time.Hour))
	time.AfterFunc(12*time.Second, func() { // longer than anybody is patient
		put(dir("a"), "usage", uses(0, 49, 5*time.Hour))
		os.Remove(filepath.Join(dir("a"), "rests"))
	})
	if j, out := must(t, "Add a line", options{}); strings.HasSuffix(j.Branch, "-2") || strings.Count(out, "runs (") != 1 {
		t.Error("the first session should have ended it:", j, out)
	}

	logins(0)
	put(dir("a"), "rests", uses(100, 49, time.Hour))
	j, err := run("Add a line", options{Once: true}, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "nothing left") {
		t.Error("a check should say it now:", err)
	}
	os.Remove(filepath.Join(dir("a"), "rests"))

	// Its session ended after all, while the task was on its way to the next login.
	until(t, "the end is on GitHub", func() bool {
		j.tell("go on")
		_, done, _ := j.came()
		return done
	})
	if err := j.cloud(Login{ID: "a", Dir: dir("a")}, new(bytes.Buffer)); err != nil || strings.HasSuffix(j.Branch, "-2") || j.Answer == "" {
		t.Error("the work was there already:", j, err)
	}
}

func TestEmpty(t *testing.T) {
	_, dir := world(t, "a")
	fast(t)
	for left, want := range map[time.Duration]bool{time.Hour: true, -time.Hour: false} {
		if put(dir("a"), "usage", uses(100, 49, left)); (Login{ID: "a"}).empty() != want {
			t.Error("a window that ended", -left, "ago is used up:", !want)
		}
	}
}

func TestCloudRunsOut(t *testing.T) {
	_, dir := world(t, "a", "b", "c")
	fast(t)
	put(dir("a"), "dies", uses(100, 49, 6*time.Hour))
	put(dir("b"), "closed", "")
	put(dir("b"), "usage", uses(32, 80, 72*time.Hour))
	put(dir("c"), "usage", uses(32, 88, 72*time.Hour))
	j, out := must(t, "Add a line", options{})
	if j.Login != "c" || !strings.HasSuffix(j.Branch, "-2") || len(strings.Split(show(t, j, "cloud.txt"), "\n")) != 2 {
		t.Error("c should go on from what a pushed:", j, out)
	}
	if j.drop() != nil || onGitHub(j) != "" {
		t.Error("a branch stayed on GitHub:", onGitHub(j))
	}

	put(dir("a"), "usage", uses(32, 50, 72*time.Hour))
	logins(0)
	j, err := run("Add a line", options{Login: "a"}, new(bytes.Buffer))
	if err == nil || j.State != "left" || !strings.Contains(err.Error(), "colony again "+j.ID) {
		t.Error("nobody can go on now, but the session is still there:", j, err)
	}
	if s := leftover(j.Repo); !strings.Contains(s, j.ID) {
		t.Error("the next chat should hear of it:", s)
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

func TestUsageStays(t *testing.T) {
	_, dir := world(t, "a")
	logins(0)
	os.Remove(filepath.Join(dir("a"), "usage"))
	if l := logins(0)[0]; l.Five != 68 || l.Read.IsZero() || time.Since(l.Asked) > time.Minute {
		t.Error("one bad moment, and the login is gone:", l)
	}
	if asked := logins(time.Hour)[0].Asked; !asked.Equal(logins(time.Hour)[0].Asked) || time.Since(asked) > time.Minute {
		t.Error("with new numbers nothing should be asked again, as each question takes seconds")
	}
	put(dir("a"), "out", "")
	if l := logins(0)[0]; !l.Read.IsZero() {
		t.Error("it is signed out")
	}
}

func TestTrust(t *testing.T) {
	_, dir := world(t, "a")
	l := config().Logins[0]
	put(dir("a"), ".claude.json", `{"big":12345678901234567890,"projects":{"/other":{"x":["<a>"]}}}`)
	for range 2 {
		if err := l.trust("/p"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir("a"), ".claude.json"))
	var c struct {
		Big      json.Number
		Projects map[string]struct {
			X   []string
			Has bool `json:"hasTrustDialogAccepted"`
		}
	}
	json.Unmarshal(b, &c)
	if c.Big != "12345678901234567890" || len(c.Projects["/other"].X) != 1 || c.Projects["/other"].Has || !c.Projects["/p"].Has {
		t.Error(string(b))
	}
	if left, _ := filepath.Glob(filepath.Join(dir("a"), ".claude.json?*")); len(left) > 0 {
		t.Error("left behind:", left)
	}
	home, _ := os.UserHomeDir()
	if l.trust(home); strings.Contains(string(b), home+`"`) {
		t.Error("a whole home folder is no project")
	}
	put(dir("a"), ".claude.json", "{broken")
	if l.trust("/p") == nil {
		t.Error("a file that nobody understands must stay as it is")
	}
}

func TestMode(t *testing.T) {
	for _, c := range [][3]string{{free, "", free}, {free, "n", checked}, {free, "No", checked}, {checked, "", checked},
		{checked, "Y", free}, {"plan", "", "plan"}, {"plan", "n", "plan"}} {
		if got := mode(c[0], c[1]); got != c[2] {
			t.Errorf("%s answered %q: %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

func TestRequest(t *testing.T) {
	o, task, err := request([]string{"--on", "cloud", "Add", "a line", "--model", "sonnet"})
	if err != nil || task != "Add a line" || o.On != "cloud" || o.Model != "sonnet" {
		t.Error(o, task, err)
	}
	if _, task, err = request([]string{"- Add --foo\n- Test it"}); err != nil || task != "- Add --foo\n- Test it" {
		t.Error("a task that begins with a dash is a task:", task, err)
	}
	for _, args := range [][]string{{"--halp"}, {"Add", "--foo"}, {"--on"}} {
		if _, task, err = request(args); err == nil {
			t.Error("no task is meant here:", args, task)
		}
	}
	if out, err := colony("run", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "colony setup") {
		t.Error(string(out), err)
	}
}

// colony is this program as a process of its own.
func colony(args ...string) *exec.Cmd {
	self, _ := os.Executable()
	c := exec.Command(self, args...)
	c.Env = append(os.Environ(), "COLONY_AS_PROGRAM=1")
	return c
}

func says(t *testing.T, args ...string) string {
	t.Helper()
	out, err := colony(args...).CombinedOutput()
	if err != nil {
		t.Fatal(args, err, string(out))
	}
	return string(out)
}

// atWork waits until so many tasks are at work and returns the ids of their processes.
func atWork(t *testing.T, n int) (pids []int) {
	t.Helper()
	for range 100 {
		pids = nil
		files, _ := filepath.Glob(home("work", "*", "pid"))
		there, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), "studio", "colony", "work", "*", "pid"))
		for _, f := range append(files, there...) {
			var pid int
			if b, _ := os.ReadFile(f); len(b) > 0 {
				fmt.Sscan(string(b), &pid)
				pids = append(pids, pid)
			}
		}
		if len(pids) == n {
			time.Sleep(300 * time.Millisecond) // until each is Claude Code and not the shell before it
			return pids
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the tasks did not start")
	return nil
}

func gone(t *testing.T, pids []int) {
	t.Helper()
	for _, p := range pids {
		if syscall.Kill(p, 0) == nil {
			t.Error("a worker goes on without its colony:", p)
		}
	}
}

func TestStopAndAgain(t *testing.T) {
	repo, _ := world(t, "a")
	t.Setenv("FAKE_WORK", "30")
	c := colony("run", "--on", "here", "Add a line")
	c.Start()
	pids := atWork(t, 1)
	id := jobs()[0].ID
	says(t, "stop", id)
	c.Wait()
	gone(t, pids)
	if s := says(t, "jobs"); !strings.HasPrefix(s, "stopped") || leftover(repo) != "" {
		t.Error("stopped by the person, so nobody should go on by itself:", s)
	}
	if all := history(repo); len(all) != 1 || all[0].State != "stopped" {
		t.Error("the history should know what was stopped:", all)
	}

	c = colony("again", id)
	c.Start()
	atWork(t, 1)
	c.Process.Kill() // now nothing can clean up
	c.Wait()
	if s := says(t, "jobs"); !strings.HasPrefix(s, "left") || !strings.Contains(leftover(repo), id) {
		t.Error("nobody waits for it any more:", s)
	}
	t.Setenv("FAKE_WORK", "0")
	pids = atWork(t, 1)
	if s := says(t, "again", id); !strings.Contains(s, "is done after") {
		t.Error(s)
	}
	gone(t, pids)
	j, _ := find(id)
	tidy(t, j)
	says(t, "drop", id)
	if s := says(t, "jobs"); s != "" || exec.Command("git", "rev-parse", "-q", "--verify", j.Branch).Run() == nil {
		t.Error("something of it is still there:", s)
	}
}

func TestTellHere(t *testing.T) {
	world(t, "a")
	c := colony("run", "--on", "here", "Wait for a word")
	c.Start()
	atWork(t, 1)
	id := jobs()[0].ID
	says(t, "tell", id, "Mind the gap")
	c.Wait()
	j, _ := find(id)
	if j.State != "done" || !strings.Contains(show(t, j, "heard.txt"), "Mind the gap") {
		t.Error("it should hear the word and end:", j)
	}
	if err := j.tell("Too late"); err == nil || !strings.Contains(err.Error(), "has ended") {
		t.Error("nobody reads this, and nobody was told:", err)
	}
	if left, _ := filepath.Glob(home("jobs", "*.msg*")); len(left) > 0 {
		t.Error("a message was left behind:", left)
	}
}

// What comes while no login has the task is not lost.
func TestTellWaiting(t *testing.T) {
	world(t, "a")
	j := &Job{ID: "x", State: "waiting", Where: "here"}
	j.save()
	defer hold(j.lock(), syscall.LOCK_EX).Close()
	if err := j.tell("Mind the gap"); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(j.dir(""), 0o700)
	ended := make(chan struct{})
	close(ended)
	j.inbox(ended)
	if b, _ := os.ReadFile(j.dir("said")); !strings.Contains(string(b), "Mind the gap") {
		t.Error("the message is gone")
	}
}

func TestOpen(t *testing.T) {
	repo, dir := world(t, "a", "b")
	put(dir("a"), "usage", uses(32, 80, 72*time.Hour))
	says(t, "_usage")
	s := says(t, "--verbose")
	for _, want := range []string{"login .claude-b\n", "Colony: account b, 68% of its five hours and 50% of its week left", "--model\nopus\n", "--permission-mode\nauto\n", "--verbose"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir("b"), ".claude.json")); !strings.Contains(string(b), repo) {
		t.Error("Claude Code will ask about trust:", string(b))
	}
	put(dir("a"), "usage", uses(32, 1, 72*time.Hour))
	says(t, "_usage")
	if s := says(t, "-c"); !strings.HasPrefix(s, "login .claude-b\n") {
		t.Error("a chat goes on with the login it was made on:", s)
	}
	if s := says(t); !strings.HasPrefix(s, "login .claude-a\n") {
		t.Error("a new chat takes the login with the most room:", s)
	}
	if s := says(t, "where"); !strings.HasPrefix(s, "a ") || !strings.Contains(s, "\nhere ") {
		t.Error(s)
	}
	if out, err := colony("check-docs", "--strict").CombinedOutput(); err == nil {
		t.Error("a command that does not exist cannot work:", string(out))
	}
}

func TestAddLogin(t *testing.T) {
	world(t, "a")
	if out := says(t, "login"); !strings.Contains(out, "Signed in.") || strings.Contains(out, "[Y/n]") {
		t.Error("where nobody can answer it should not ask:", out)
	}
	if ls := config().Logins; len(ls) != 2 || ls[1].ID != "account-2" || filepath.Base(ls[1].Dir) != ".claude-account-2" {
		t.Error(ls)
	}
	if out := says(t, "version"); !strings.HasPrefix(out, "colony ") {
		t.Error(out)
	}
}
