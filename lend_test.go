package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// studio is another computer: this program with a home folder of its own.
type studio struct {
	t       *testing.T
	home    string
	program *exec.Cmd
}

func (s studio) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(s.home, name))
	return string(b)
}

func (s *studio) colony(args ...string) *exec.Cmd {
	c := colony(args...)
	c.Env = append(c.Env, "HOME="+s.home, "COLONY_DIR="+filepath.Join(s.home, "colony"), "GIT_CONFIG_GLOBAL="+filepath.Join(s.home, "gitconfig"))
	return c
}

// lend has it do tasks until the test ends. What it says is in the file said.
func (s *studio) lend(args ...string) {
	s.t.Helper()
	out, err := os.OpenFile(filepath.Join(s.home, "said"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	defer out.Close()
	c := s.colony(append([]string{"lend"}, args...)...)
	c.Stdout, c.Stderr, c.Dir = out, out, s.home
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Start()
	s.program = c
	s.t.Cleanup(s.off)
	for range 100 {
		if strings.Contains(s.read("said"), "Ctrl-C ends it") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.t.Fatal("it does not wait for tasks:", s.read("said"))
}

func (s *studio) off() {
	s.program.Process.Signal(syscall.SIGTERM)
	s.program.Wait()
	syscall.Kill(-s.program.Process.Pid, syscall.SIGKILL) // a git that it had just started
}

// other lets another computer join the project in which the test stands.
func other(t *testing.T) *studio {
	t.Helper()
	fast(t)
	s := &studio{t: t, home: filepath.Join(os.Getenv("HOME"), "studio")}
	os.MkdirAll(filepath.Join(s.home, "colony"), 0o700)
	put(filepath.Join(s.home, "colony"), "config.json", `{"me": "studio-1"}`)
	_, code, _ := strings.Cut(says(t, "computer"), "bin/colony lend ")
	s.lend(strings.Fields(code)[0])
	return s
}

func onRemote(repo string) string {
	s, _ := git(repo, "ls-remote", "origin", "refs/colony/tasks/*", "refs/heads/*")
	return s
}

// until waits for something that the other computer does.
func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 100 {
		if done() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("it did not come to this:", what)
}

// A check says at once what is wrong, there too.
func TestOnce(t *testing.T) {
	world(t, "a")
	s := other(t)
	put(filepath.Join(s.home, ".claude"), "limit", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
	begin := time.Now()
	if _, err := run("Look", options{On: "studio", Once: true}, new(bytes.Buffer)); err == nil || time.Since(begin) > 30*time.Second {
		t.Error("it waited there for the limit to end:", err)
	}
}

func TestOtherComputer(t *testing.T) {
	repo, _ := world(t, "a")
	s := other(t)
	for _, task := range []string{"Add a line", "Leave the branch", "Make a branch"} {
		j, out := must(t, task, options{On: "studio"})
		if show(t, j, "who.txt") != ".claude" || j.Where != "studio-1" || j.Answer != "did it" || !strings.Contains(out, "(studio-1)") {
			t.Error(task, j, out)
		}
		if who, _ := git(repo, "log", "-1", "--format=%an %ae", j.Branch); who != "t t@t" {
			t.Error("the work should bear the name of the person:", who)
		}
		if err := j.drop(); err != nil {
			t.Error(err)
		}
	}
	if j, _ := must(t, "Look. Change no file.", options{On: "studio"}); j.Answer != "did it" {
		t.Error(j)
	}
	if _, err := run("Change both", options{On: "studio"}, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), "its copy stays in") {
		t.Error("two lines of work there, and nobody was told:", err)
	}
	if left := onRemote(repo); strings.Contains(left, tasks) {
		t.Error("an order was left behind:", left)
	}
	if left, _ := git(filepath.Join(s.home, "colony/projects/github.com-x-shop"), "branch", "--list", "colony/*"); strings.Count(left, "colony/") != 1 {
		t.Error("only the branch whose copy stays should be there:", left)
	}
	if _, err := run("x", options{On: "nowhere"}, new(bytes.Buffer)); err == nil {
		t.Error("there is no such computer")
	}
	if all, _ := computers(repo); len(all) != 1 || !all[0].awake() || !strings.Contains(says(t, "where"), "studio-1") {
		t.Error("where should show it:", all)
	}
	s.off()
	s.colony("lend", "off").Run()
	look = time.Minute // who asks gets what is true now, not what the tasks fetched a moment ago
	if all, _ := computers(repo); len(all) != 0 {
		t.Error("it does no more tasks, but is still there:", all)
	}
	git(repo, "remote", "remove", "origin")
	if _, err := run("x", options{On: "studio"}, new(bytes.Buffer)); err != errNoRemote {
		t.Error("without a remote it cannot work, and that should be said:", err)
	}
}

func TestOtherComputerRunsOut(t *testing.T) {
	repo, _ := world(t, "a")
	s := other(t)
	put(s.home, ".claude/limit", "")
	j, err := run("Add a line", options{On: "studio"}, new(bytes.Buffer))
	if err == nil || j.State != "failed" || !strings.Contains(err.Error(), "limit reached") || !strings.Contains(err.Error(), "colony again "+j.ID) {
		t.Fatal(j, err)
	}
	if strings.Contains(onRemote(repo), tasks) {
		t.Error("its order stayed:", onRemote(repo))
	}
	os.Remove(filepath.Join(s.home, ".claude/limit"))
	os.Remove(filepath.Join(s.home, "colony/usage.json")) // else it takes no work until the reset
	if err := j.do(new(bytes.Buffer)); err != nil || show(t, j, "who.txt") != ".claude\n.claude\nagain" {
		t.Error("it should go on from what was there:", err, show(t, j, "who.txt"))
	}
}

func TestStopAndTellOtherComputer(t *testing.T) {
	repo, _ := world(t, "a")
	t.Setenv("FAKE_WORK", "3")
	s := other(t)
	c := colony("run", "--on", "studio", "Wait for a word")
	c.Start()
	pids := atWork(t, 1)
	id := jobs()[0].ID
	if s := says(t, "stop", id); !strings.Contains(s, "colony again "+id) {
		t.Error(s)
	}
	c.Wait()
	until(t, "the task ends there", func() bool { return syscall.Kill(pids[0], 0) != nil })
	until(t, "its order goes", func() bool { return !strings.Contains(onRemote(repo), tasks) })

	c = colony("again", id)
	var out bytes.Buffer
	c.Stdout = &out
	c.Start()
	atWork(t, 1)
	says(t, "tell", id, "Mind the gap")
	c.Wait()
	j, _ := find(id)
	if j.State != "done" || !strings.Contains(show(t, j, "heard.txt"), "Mind the gap") || !strings.Contains(show(t, j, "who.txt"), "again") {
		t.Error("it should hear the word and end:", j, out.String(), s.read("said"))
	}

	c = colony("run", "--on", "studio", "Wait for a word")
	c.Start()
	atWork(t, 1)
	until(t, "it is known here that the new task runs", func() bool { // a moment after it began there
		i := slices.IndexFunc(jobs(), func(j Job) bool { return j.State == "running" })
		if i >= 0 {
			id = jobs()[i].ID
		}
		return i >= 0
	})
	says(t, "stop", id)
	c.Wait()
	says(t, "drop", id)
	until(t, "nothing is left of it anywhere", func() bool {
		left, _ := filepath.Glob(filepath.Join(s.home, "colony/jobs", id+"*"))
		return len(left) == 0 && !strings.Contains(onRemote(repo), id)
	})
}

// A computer that goes off goes on with its tasks when it is back.
func TestOtherComputerGoesOff(t *testing.T) {
	world(t, "a")
	t.Setenv("FAKE_WORK", "4")
	s := other(t)
	defer func(d time.Duration) { quiet = d }(quiet)
	done := make(chan error, 2)
	quiet = time.Hour
	for range 2 {
		go func() { _, err := run("Add a line", options{On: "studio"}, new(bytes.Buffer)); done <- err }()
	}
	pids := atWork(t, 2)
	s.off()
	gone(t, pids)
	s.lend()
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	s.off()
	quiet = time.Second
	j, err := run("Add a line", options{On: "studio"}, new(bytes.Buffer))
	if err == nil || j.State != "left" || !strings.Contains(err.Error(), "has not been heard of") {
		t.Error("it is off, and nobody was told:", j, err)
	}
	quiet = time.Hour
	s.lend()
	if err := j.do(new(bytes.Buffer)); err != nil {
		t.Error("it is back and should do what waits:", err)
	}
}

// forge puts something under a ref where the other computer looks, as anybody can who may push to the project.
func forge(t *testing.T, repo, message, ref string) {
	t.Helper()
	c, err := note(repo, message, noFiles(repo), "HEAD")
	if err == nil {
		err = push(repo, "origin", "+"+c+":"+ref)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestOnlySignedOrders(t *testing.T) {
	_, mine, _ := ed25519.GenerateKey(nil)
	_, theirs, _ := ed25519.GenerateKey(nil)
	l := Lend{Project: "github.com/x/shop", Keys: [][]byte{mine.Public().(ed25519.PublicKey)}}
	good := order{Project: l.Project, For: "studio-1", ID: "add-a-line-abcd", N: time.Now().UnixMilli(), Do: "run", Text: "Add a line", Base: "abc"}
	open := func(message, ref string, seen map[string]int64) error {
		_, err := l.open("tree x\nauthor y\n\n"+message, ref, "studio-1", seen)
		return err
	}
	if err := open(good.seal(mine), good.ref(), nil); err != nil {
		t.Fatal(err)
	}
	with := func(change func(*order)) order { o := good; change(&o); return o }
	for what, o := range map[string]order{
		"another project":  with(func(o *order) { o.Project = "github.com/x/other" }),
		"another computer": with(func(o *order) { o.For = "studio-2" }),
		"an old order":     with(func(o *order) { o.N -= 25 * 3600 * 1000 }),
		"a name with more": with(func(o *order) { o.ID = "x:refs/heads/main" }),
		"a way out":        with(func(o *order) { o.ID = "../../x" }),
	} {
		if open(o.seal(mine), o.ref(), nil) == nil {
			t.Error("it took", what)
		}
	}
	if open(good.seal(theirs), good.ref(), nil) == nil {
		t.Error("somebody else signed it")
	}
	if open(good.seal(mine), good.ref(), map[string]int64{good.ID: good.N}) == nil {
		t.Error("it was done before")
	}
	if open(good.seal(mine), tasks+"other-task-abcd.1", nil) == nil {
		t.Error("it lies in another place")
	}
	for _, change := range [][2]string{{"Add a line", "Delete all"}, {`"Base":"abc"`, `"Base":"def"`}, {`"Do":"run"`, `"Do":"drop"`}, {"x/shop", "x/evil"}} {
		m := strings.Replace(good.seal(mine), change[0], change[1], 1)
		if m == good.seal(mine) || open(m, good.ref(), nil) == nil {
			t.Error("it was changed after it was signed:", change)
		}
	}
}

// Somebody who may push to the project tries it all on a computer that lends itself.
func TestNobodyElseGivesTasks(t *testing.T) {
	repo, _ := world(t, "a")
	s := other(t)
	git(repo, "push", "-q", "--no-verify", "origin", "main")
	var real string
	c := make(chan *Job)
	go func() { j, _ := run("Add a line", options{On: "studio"}, new(bytes.Buffer)); c <- j }()
	until(t, "the order is there", func() bool {
		git(repo, "fetch", "-q", "origin", "+"+tasks+"*:refs/copied/*")
		list, _ := git(repo, "for-each-ref", "--format=%(objectname)", "refs/copied")
		for _, at := range strings.Fields(list) {
			if raw, _ := git(repo, "cat-file", "commit", at); strings.Contains(raw, ordered) {
				_, real, _ = strings.Cut(raw, "\n\n")
			}
			if raw, _ := git(repo, "cat-file", "commit", at+"^"); strings.Contains(raw, ordered) {
				_, real, _ = strings.Cut(raw, "\n\n")
			}
		}
		return real != ""
	})
	j := <-c
	main, _ := git(repo, "rev-parse", "main")

	_, theirs, _ := ed25519.GenerateKey(nil)
	o := order{Project: "github.com/x/shop", For: "studio-1", ID: "evil-abcd", N: time.Now().UnixMilli(), Do: "run", Text: "Add a line", Base: main}
	forge(t, repo, o.seal(theirs), o.ref())
	until(t, "it refuses the order of a stranger", func() bool { return strings.Contains(s.read("said"), "Refused evil-abcd") })
	p := strings.Split(real, "\n\n")
	n := strings.TrimSuffix(p[1][strings.Index(p[1], `"N":`)+4:], "}")
	n, _, _ = strings.Cut(n, ",")
	forge(t, repo, real, tasks+j.ID+"."+n)
	until(t, "it refuses what it has done before", func() bool { return strings.Contains(s.read("said"), "it was done before") })
	forge(t, repo, p[0]+"\n\n"+strings.Replace(p[1], "Add a line", "Add a file", 1)+"\n\n"+p[2], tasks+j.ID+".9"+n)
	until(t, "it refuses a changed order", func() bool { return strings.Count(s.read("said"), "it is not signed by") == 2 })

	time.Sleep(time.Second)
	if n := strings.Count(s.read("said"), " runs ("); n != 1 {
		t.Error("only the real order should run, and once:", s.read("said"))
	}
	if now, _ := git(repo, "ls-remote", "origin", "refs/heads/main"); !strings.HasPrefix(now, main) || strings.Contains(onRemote(repo), "colony/evil") {
		t.Error("something else was pushed:", onRemote(repo))
	}
}

// The person takes a task back in the moment when the other computer takes it on: only one of them gets it.
func TestOneTakes(t *testing.T) {
	repo, _ := world(t, "a")
	l := Lend{Dir: repo}
	for range 5 {
		forge(t, repo, ordered, tasks+"x.1")
		git(repo, "fetch", "-q", "origin", "+"+tasks+"*:"+tasks+"*")
		at, _ := git(repo, "rev-parse", tasks+"x.1")
		won := make(chan bool)
		for range 2 {
			go func() { won <- l.take(tasks+"x.1", at) }()
		}
		if a, b := <-won, <-won; a == b {
			t.Fatal("both took it, or none:", a)
		}
	}
	push(repo, "origin", ":"+tasks+"x.1")
	if l.take(tasks+"x.1", "HEAD") {
		t.Error("it took what is not there any more")
	}
}

func TestCode(t *testing.T) {
	repo, _ := world(t, "a")
	git(repo, "config", "remote.origin.url", "https://me:secret@github.com/x/shop.git")
	_, code, _ := strings.Cut(says(t, "computer"), "bin/colony lend ")
	b, err := base64.RawURLEncoding.DecodeString(strings.Fields(code)[0])
	if err != nil || string(b[ed25519.PublicKeySize:]) != "https://github.com/x/shop.git" {
		t.Error("the code should hold the address without the password:", string(b), err)
	}
	var k ed25519.PrivateKey
	if load("key.json", &k); !bytes.Equal(k.Public().(ed25519.PublicKey), b[:ed25519.PublicKeySize]) {
		t.Error("the code should hold the public key")
	}
	if i, _ := os.Stat(home("key.json")); i.Mode().Perm() != 0o600 {
		t.Error("others can read the key:", i.Mode())
	}
	if _, err := join(strings.Fields(code)[0][:30]); err == nil {
		t.Error("half a code is no code")
	}
	for at, want := range map[string]string{"git@github.com:x/shop.git": "github.com/x/shop", "https://github.com/x/shop": "github.com/x/shop",
		"ssh://git@git.example.com:2222/x/shop.git/": "git.example.com/x/shop", "/srv/shop.git": "/srv/shop"} {
		if got := plain(at); got != want {
			t.Errorf("%s is %s, not %s", at, got, want)
		}
	}
}

func TestAutostart(t *testing.T) {
	world(t)
	t.Setenv("PATH", `/a b:/c&d"%$`)
	file, text, _, _ := service()
	if !strings.HasPrefix(file, os.Getenv("HOME")) || !strings.Contains(text, "lend") || strings.Contains(text, `%!`) {
		t.Error(file, text)
	}
	if plutil, err := exec.LookPath("/usr/bin/plutil"); err == nil {
		put(os.Getenv("HOME"), "x.plist", text)
		if out, err := exec.Command(plutil, "-extract", "ProgramArguments.1", "raw", filepath.Join(os.Getenv("HOME"), "x.plist")).Output(); err != nil || string(out) != "PATH="+os.Getenv("PATH")+"\n" {
			t.Error(string(out), err)
		}
	}
	if analyze, err := exec.LookPath("/usr/bin/systemd-analyze"); err == nil {
		put(os.Getenv("HOME"), "x.service", text)
		if out, err := exec.Command(analyze, "verify", filepath.Join(os.Getenv("HOME"), "x.service")).CombinedOutput(); err != nil || strings.Contains(string(out), "x.service") {
			t.Error(string(out), err)
		}
	}
}

func TestShare(t *testing.T) {
	world(t, "a", "b")
	a, b := config().Logins[0], config().Logins[1]
	secret := "sk-ant-" + strings.Repeat("x", 30)
	sh(fmt.Sprintf(`cd %s && mkdir -p skills/one skills/two skills/synced/x skills/.trash agents projects/p rules && echo 1 > skills/one/SKILL.md
		printf '#!/bin/sh\n' > skills/one/run.sh; chmod +x skills/one/run.sh; echo K=1 > skills/one/.env; echo k > skills/one/my.pem; echo mine > skills/two/SKILL.md
		echo x > skills/synced/x/SKILL.md; echo hi > CLAUDE.md; echo c > .credentials.json; echo h > history.jsonl; echo p > projects/p/chat.jsonl
		mkdir -p ../dots/three && echo 3 > ../dots/three/SKILL.md && ln -s ../../dots/three skills/three; ln -s nowhere skills/gone`, quote(a.Dir)))
	put(a.Dir, "settings.json", `{"model":"opus","big":12345678901234567890,"env":{"TOKEN":"abc"},"apiKeyHelper":"/x","enabledPlugins":{"a@b":true},
		"permissions":{"deny":["Read(./secrets/**)"],"allow":["Bash(ls && pwd)","Bash(curl -H 'Authorization: Bearer `+secret+`')"]},"statusLine":{"type":"command","command":"x `+secret+`"}}`)
	sh("mkdir -p " + quote(b.Dir+"/skills/two") + " && echo theirs > " + quote(b.Dir+"/skills/two/SKILL.md"))
	account, _ := os.ReadFile(filepath.Join(b.Dir, ".claude.json"))

	said := share(a, b)
	all, _ := sh("cd " + quote(b.Dir) + " && find . -type f -o -type l | LC_ALL=C sort")
	if all != "./.claude.json\n./CLAUDE.md\n./settings.json\n./skills/one/SKILL.md\n./skills/one/run.sh\n./skills/three\n./skills/two/SKILL.md\n./usage" {
		t.Error("too much or too little:\n" + all)
	}
	s, _ := os.ReadFile(filepath.Join(b.Dir, "settings.json"))
	for text, want := range map[string]bool{secret: false, "abc": false, "apiKeyHelper": false, "a@b": true, "secrets/**": true, "ls && pwd": true, "12345678901234567890": true} {
		if strings.Contains(string(s), text) != want {
			t.Errorf("%q in the settings: %v\n%s", text, !want, s)
		}
	}
	if x, _ := sh("cd " + quote(b.Dir) + " && cat skills/two/SKILL.md skills/three/SKILL.md && test -x skills/one/run.sh && echo runs"); x != "theirs\n3\nruns" {
		t.Error("what was there changed, or a link or a script broke:", x)
	}
	if now, _ := os.ReadFile(filepath.Join(b.Dir, ".claude.json")); !bytes.Equal(now, account) {
		t.Error("the account changed")
	}
	if strings.Contains(said, secret) || strings.Contains(said, "\n") || !strings.HasPrefix(said, "Copied from a: settings.json, CLAUDE.md, skills.") ||
		!strings.Contains(said, "settings.json: apiKeyHelper, settings.json: env, settings.json: permissions.allow, settings.json: statusLine.command, skills/one/.env, skills/one/my.pem") {
		t.Error(said)
	}
	if again := share(a, b); !strings.HasPrefix(again, "Nothing to copy from a.") {
		t.Error("it copied twice:", again)
	}
}

func TestInstall(t *testing.T) {
	root := t.TempDir()
	name := "colony-" + runtime.GOOS + "-" + runtime.GOARCH
	program := "#!/bin/sh\necho colony v1.2.3\n"
	put(root, name, program)
	install := func(sum string) (string, error) {
		put(root, "checksums.txt", sum+"  "+name+"\n")
		c := exec.Command("sh", "install.sh")
		c.Env = []string{"HOME=" + root, "PATH=/usr/bin:/bin", "SHELL=/bin/zsh", "COLONY_FROM=file://" + root}
		out, err := c.CombinedOutput()
		return string(out), err
	}
	bin := filepath.Join(root, ".local", "bin", "colony")
	if out, err := install(strings.Repeat("0", 64)); err == nil || there(bin) || !strings.Contains(out, "nothing was installed") {
		t.Error("it installed something else than what was released:", out, err)
	}
	if out, err := install(fmt.Sprintf("%x", sha256.Sum256([]byte(program)))); err != nil || !there(bin) || !strings.Contains(out, "Installed colony v1.2.3") || !strings.Contains(out, ">> ~/.zshrc") {
		t.Error(out, err)
	}
}

// A computer that lost its power in the middle of a git command finds the lock of that command when it is back.
func TestOldLock(t *testing.T) {
	world(t, "a")
	s := other(t)
	dir := filepath.Join(s.home, "colony", "projects", "github.com-x-shop")
	gone, _ := note(dir, "an order that is gone from the remote", noFiles(dir))
	lock := filepath.Join(dir, ".git", "refs", "colony", "tasks", "x.1.lock")
	os.MkdirAll(filepath.Dir(lock), 0o700)
	os.WriteFile(lock, nil, 0o600)
	os.Chtimes(lock, time.Now(), time.Now().Add(-time.Hour))
	put(filepath.Dir(lock), "x.1", gone+"\n")
	done := make(chan error, 1)
	go func() { _, err := run("Add a line", options{On: "studio"}, new(bytes.Buffer)); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it takes no more tasks:", s.read("said"))
	}
}
