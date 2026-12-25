package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Job is one task that runs beside the chat, on a branch of its own.
type Job struct {
	ID, Task, Repo, Branch, Base string
	Where, Login, URL, State     string // State: waiting, running, done, failed; or left, when nobody waits for it any more
	Answer                       string
	Pid                          int
	Started, Ended               time.Time
}

func (j *Job) save() { save(filepath.Join("jobs", j.ID+".json"), j) }

// jobs lists every task. One whose colony has ended, for whatever reason, no longer holds its lock.
func jobs() (out []Job) {
	files, _ := filepath.Glob(home("jobs", "*.json"))
	for _, f := range files {
		var j Job
		load(filepath.Join("jobs", filepath.Base(f)), &j)
		if j.State == "waiting" || j.State == "running" {
			if l := hold(filepath.Join("jobs", j.ID+".lock"), syscall.LOCK_EX|syscall.LOCK_NB); l != nil {
				l.Close()
				j.State = "left"
			}
		}
		out = append(out, j)
	}
	return out
}

func find(id string) (*Job, error) {
	for _, j := range jobs() {
		if j.ID == id {
			return &j, nil
		}
	}
	return nil, fmt.Errorf("no task is called %q; `colony jobs` lists them", id)
}

// running counts the tasks on each login and on each place.
func running() (login, place map[string]int) {
	login, place = map[string]int{}, map[string]int{}
	for _, j := range jobs() {
		if j.State == "running" {
			login[j.Login]++
			place[j.Where]++
		}
	}
	return login, place
}

var word = regexp.MustCompile(`[a-z0-9]+`)

func name(task string) string {
	w := word.FindAllString(strings.ToLower(task), -1)
	return fmt.Sprintf("%.32s-%s", strings.Join(w[:min(4, len(w))], "-"), strings.ToLower(rand.Text()[:4]))
}

func title(task string) string {
	t, _, _ := strings.Cut(strings.TrimSpace(task), "\n")
	if r := []rune(t); len(r) > 70 {
		t = string(r[:69]) + "…"
	}
	return t
}

type options struct{ on, login, model string }

// elsewhere is a failure that another login may not have.
type elsewhere string

func (e elsewhere) Error() string { return string(e) }

// run does one task to its end: it says where it runs, then what came out.
func run(task string, o options, out io.Writer) (*Job, error) {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return nil, fmt.Errorf("this folder is no git project, so a task cannot get a copy of its own: git init, and commit once")
	}
	j := &Job{ID: name(task), Task: task, Repo: repo, Where: o.on, State: "waiting", Pid: os.Getpid(), Started: time.Now()}
	j.Branch = "colony/" + j.ID
	if j.Base, err = git(wd, "rev-parse", "HEAD"); err != nil {
		return nil, fmt.Errorf("the project has no commit yet")
	}
	if j.Where == "" && github(repo) {
		j.Where = "cloud"
	}
	defer hold(filepath.Join("jobs", j.ID+".lock"), syscall.LOCK_EX).Close()
	j.save()
	if s, _ := git(wd, "status", "--porcelain"); s != "" {
		fmt.Fprintf(out, "%s starts from the last commit, without %d changed files\n", j.ID, strings.Count(s, "\n")+1)
	}
	err = j.try(o, out)
	j.finish(err, out)
	return j, err
}

// project is the main folder of a project, also when we stand in one of its worktrees.
func project(dir string) (string, error) {
	s, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return strings.TrimSuffix(s, "/.git"), err
}

func github(repo string) bool {
	s, _ := git(repo, "config", "remote.origin.url")
	return strings.Contains(s, "github.com")
}

// try gives the task to a login, and to the next one when that one has no room after all.
func (j *Job) try(o options, out io.Writer) (err error) {
	if o.model == "" {
		o.model = config().Model
	}
	tried := map[string]bool{}
	var p Place
	for {
		l, e := j.pick(o, tried, &p)
		if e != nil {
			if err != nil {
				return fmt.Errorf("%v (%v)", e, err)
			}
			return e
		}
		tried[l.Name] = true
		if j.Where == "cloud" {
			err = j.cloud(l, o.model, out)
		} else {
			err = j.work(l, p, o.model, out)
		}
		if _, next := err.(elsewhere); !next {
			return err
		}
		fmt.Fprintf(out, "%s: login %s: %v\n", j.ID, l.Name, err)
	}
}

// pick waits until a login and a place are free and takes them.
func (j *Job) pick(o options, tried map[string]bool, p *Place) (l Login, err error) {
	for ; ; time.Sleep(3 * time.Second) {
		ls, c := logins(10*time.Minute), config()
		if len(ls) == 0 {
			return l, fmt.Errorf("Colony knows no login yet: colony setup")
		}
		_, n := running()
		if j.Where == "" { // no GitHub: the least busy computer
			*p = freest(c.Computers, n)
		} else if j.Where != "cloud" && p.Name == "" {
			if *p, err = named(j.Where, c.Computers); err != nil {
				return l, err
			}
		}
		full := false
		locked(func() {
			on, at := running()
			if p.Name == "here" && at["here"] >= slots() {
				full = true
				return
			}
			for _, x := range rank(ls, on, time.Now()) {
				if tried[x.Name] || o.login != "" && o.login != x.Name {
					continue
				}
				if on[x.Name] >= c.Most {
					full = true
					continue
				}
				l = x
				j.Login, j.State = l.Name, "running"
				if p.Name != "" {
					j.Where = p.Name
				}
				j.save()
				return
			}
		})
		if l.Name != "" {
			return l, nil
		} else if !full {
			return l, fmt.Errorf("no login has room for this now; `colony where` shows when")
		}
	}
}

func named(n string, others []Place) (Place, error) {
	for _, p := range append([]Place{here()}, others...) {
		if p.Name == n {
			return p, nil
		}
	}
	return Place{}, fmt.Errorf("there is no computer called %q; `colony where` shows them", n)
}

func (j *Job) finish(err error, out io.Writer) {
	j.Ended, j.State = time.Now(), "done"
	if err != nil {
		if j.State, j.Answer = "failed", err.Error(); errors.As(err, new(quiet)) {
			j.State = "left"
		}
		j.save()
		return
	}
	j.save()
	stat, _ := git(j.Repo, "diff", "--shortstat", j.Base+"..."+j.Branch)
	if stat == "" {
		stat = "no file changed"
		j.drop()
	} else {
		stat = "branch " + j.Branch + ": " + stat
	}
	fmt.Fprintf(out, "\n%s is done after %s (%s, login %s), %s\n\n%s\n", j.ID, j.took(), j.Where, j.Login, strings.TrimSpace(stat), j.Answer)
}

func (j *Job) took() string {
	e := j.Ended
	if e.IsZero() {
		e = time.Now()
	}
	d := e.Sub(j.Started).Round(time.Second)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// drop removes a task's branch, here and on GitHub. Its copy goes too when nothing in it is unsaved.
func (j *Job) drop() {
	tree := here().tree(j)
	git(j.Repo, "worktree", "remove", tree)
	git(j.Repo, "branch", "-D", j.Branch)
	if j.URL != "" {
		git(j.Repo, "push", "-q", "origin", "--delete", j.Branch)
	}
}

// forget removes what Colony wrote down about a task.
func (j *Job) forget() {
	files, _ := filepath.Glob(home("jobs", j.ID+".*"))
	for _, f := range files {
		os.Remove(f)
	}
}

const order = `%s

You work alone on this, in a copy of the project on the branch %s. Nobody can answer a question: decide it yourself and say so at the end. Commit your work on this branch and leave every other branch alone. %s`

// work does the task with a second Claude Code on one of the person's computers. What a login that ran out has written
// stays in the copy, and the next login goes on from it.
func (j *Job) work(l Login, p Place, model string, out io.Writer) error {
	text := fmt.Sprintf(order, j.Task, j.Branch, "Push nothing. Your last message is the answer: what changed, what you tried, what is open, in a few lines.")
	if _, err := p.sh("test -d " + quote(p.tree(j))); err == nil {
		text += "\n\nSomebody began this and had to stop. Look at the files and at git status first, and go on from there."
	} else if err := p.copy(j); err != nil {
		return err
	}
	args := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "auto", "--model", model}
	line := "cd " + quote(p.tree(j)) + " && "
	if p.At != "" && l.Dir != "" {
		line += `CLAUDE_CONFIG_DIR="$HOME/` + filepath.Base(l.Dir) + `" `
	}
	line += "TMPDIR=" + quote(p.temp(j)) + " exec " + quote(args...)
	c := p.command(context.Background(), line)
	c.Env, c.Stdin = l.env(), strings.NewReader(text)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	log, err := os.Create(home("jobs", j.ID+"."+l.Name+".jsonl"))
	if err != nil {
		return err
	}
	defer log.Close()
	c.Stderr = log
	pipe, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		return err
	}
	defer endWith(c.Process.Pid)()
	fmt.Fprintf(out, "%s runs on %s, login %s\n", j.ID, computer(p), l.Name)
	answer, failed := l.listen(io.TeeReader(pipe, log))
	c.Wait()
	if failed {
		return elsewhere("stopped before the end: " + short(answer))
	}
	j.Answer = answer
	return p.back(j)
}

func computer(p Place) string {
	if p.At == "" {
		return "this computer"
	}
	return p.Name
}

// listen follows what a Claude Code writes and returns its last words. A login that is refused gets no work until then.
func (l Login) listen(r io.Reader) (answer string, failed bool) {
	failed = true
	in := bufio.NewReader(r)
	for {
		b, err := in.ReadBytes('\n')
		var e struct {
			Type, Result string
			IsError      bool `json:"is_error"`
			Limit        struct {
				Status   string
				ResetsAt int64
			} `json:"rate_limit_info"`
		}
		json.Unmarshal(b, &e)
		switch {
		case e.Type == "result":
			answer, failed = e.Result, e.IsError
		case e.Type == "rate_limit_event" && e.Limit.Status == "rejected":
			l.refuse(time.Unix(e.Limit.ResetsAt, 0))
		}
		if err != nil {
			return answer, failed
		}
	}
}

// endWith ends a worker together with us, also when somebody presses Ctrl-C or closes the chat.
func endWith(pid int) (stop func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		if _, ok := <-c; ok {
			syscall.Kill(-pid, syscall.SIGTERM)
			os.Exit(130)
		}
	}()
	return func() { signal.Stop(c); close(c) }
}

const mark = "Colony-Done"

// cloud opens a session of Claude Code in the cloud and waits for its branch. Everything comes back through git.
func (j *Job) cloud(l Login, model string, out io.Writer) error {
	from, text := j.Base, fmt.Sprintf(order, j.Task, "%[1]s", "Begin with `git fetch origin %[1]s && git checkout %[1]s`. "+
		"Push to this branch after each step. When all is done, push one last empty commit to it (`git commit --allow-empty`): "+
		"its first line is `"+mark+"`, then an empty line, then your answer: what changed, what you tried, what is open, in a few lines.")
	if j.URL != "" { // the login before this one ran out; its session may wake up again, so this one gets its own branch
		from, _ = git(j.Repo, "rev-parse", j.Branch)
		j.Branch += "-2"
		text += "\n\nSomebody began this and had to stop. Look at git log first and go on from there."
	}
	text = strings.ReplaceAll(text, "%[1]s", j.Branch)
	if _, err := git(j.Repo, "push", "-q", "origin", from+":refs/heads/"+j.Branch); err != nil {
		return fmt.Errorf("GitHub did not take the branch: %v", err)
	}
	git(j.Repo, "branch", "-f", j.Branch, from)
	said := l.terminal(j.Repo, model, text)
	if j.URL = page.FindString(said); j.URL == "" {
		if strings.Contains(said, "Trust this folder") {
			return elsewhere("Claude Code there does not know yet that you trust this project: colony setup")
		}
		return elsewhere("the cloud did not start: " + said)
	}
	j.save()
	fmt.Fprintf(out, "%s runs in the cloud, login %s: %s\n", j.ID, l.Name, j.URL)
	return j.wait(l)
}

var page = regexp.MustCompile(`https://claude\.ai/code/session_\w+`)

// terminal runs `claude --cloud`, which wants a terminal, and returns what it says. A question that only the person may
// answer ends it.
func (l Login) terminal(dir, model, text string) string {
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()
	c := exec.CommandContext(ctx, "script", "-q", "/dev/null", "claude", "--model", model, "--cloud", text)
	if runtime.GOOS != "darwin" {
		c = exec.CommandContext(ctx, "script", "-qec", `claude --model "$COLONY_MODEL" --cloud "$COLONY_ORDER"`, "/dev/null")
	}
	c.Dir, c.Env = dir, l.env("COLONY_MODEL="+model, "COLONY_ORDER="+text)
	pipe, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		return err.Error()
	}
	said, b := "", make([]byte, 4096)
	for {
		n, err := pipe.Read(b)
		if said += string(b[:n]); err != nil || strings.Contains(said, "Trust this folder") {
			break
		}
	}
	stop()
	c.Wait()
	return short(said)
}

// quiet is a cloud session that does not push any more. It is not over; the chat hears of it and may go on waiting.
type quiet string

func (q quiet) Error() string { return string(q) }

var patience, look, fresh = 20 * time.Minute, 5 * time.Second, time.Minute

// wait looks at the branch on GitHub every few seconds until the last commit says that all is done.
func (j *Job) wait(l Login) error {
	last, _ := git(j.Repo, "rev-parse", j.Branch)
	since, asked := time.Now(), time.Now()
	for ; ; time.Sleep(look) {
		s, err := git(j.Repo, "ls-remote", "origin", "refs/heads/"+j.Branch)
		if at, _, ok := strings.Cut(s, "\t"); err == nil && ok && at != last {
			if _, err := git(j.Repo, "fetch", "-q", "origin", "+refs/heads/"+j.Branch+":refs/heads/"+j.Branch); err != nil {
				continue
			}
			last, since = at, time.Now()
			if m, _ := git(j.Repo, "log", "-1", "--format=%B", at); strings.HasPrefix(m, mark) {
				m, _, _ = strings.Cut(m, "\n\nCo-Authored-By:")
				j.Answer = strings.TrimSpace(strings.TrimPrefix(m, mark))
				git(j.Repo, "branch", "-f", j.Branch, at+"^") // the work, without the mark
				return nil
			}
		}
		if time.Since(since) > patience {
			return quiet(fmt.Sprintf("it has pushed nothing for %d minutes and may wait for an answer. See %s, answer with `colony tell %s \"...\"`, go on waiting with `colony wait %[3]s`",
				int(patience.Minutes()), j.URL, j.ID))
		}
		if time.Since(asked) > patience/4 && time.Since(since) > patience/4 {
			if asked = time.Now(); l.empty() {
				return elsewhere("has nothing left, so its cloud session stands still")
			}
		}
	}
}

// empty asks whether a login has used up a window.
func (l Login) empty() bool {
	for _, x := range logins(fresh) {
		if x.Name == l.Name && !x.Read.IsZero() {
			return x.Five < 1 || x.Week < 1
		}
	}
	return false
}

// tell gives a running cloud session a message.
func (j *Job) tell(text string) error {
	for _, l := range config().Logins {
		if l.Name == j.Login && j.URL != "" {
			if s := string(l.ask("-p", text, "--cloud", filepath.Base(j.URL), "--output-format", "json")); !strings.Contains(s, `"ok":true`) {
				return fmt.Errorf("the message did not arrive: %s", short(s))
			}
			return nil
		}
	}
	return fmt.Errorf("only a task in the cloud can get a message")
}

var codes = regexp.MustCompile("\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b[\\[(][0-9;?<>=]*[a-zA-Z]|[\x00-\x08\x0e-\x1f]")

// short is a program's output on one line, without colours.
func short(s string) string {
	s = strings.Join(strings.Fields(codes.ReplaceAllString(s, " ")), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500]) + "…"
	}
	return s
}
