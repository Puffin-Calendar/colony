package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Job is one task that runs beside the chat, in a copy of the project on a branch of its own.
type Job struct {
	ID, Task, Repo, Branch, Base string
	Where, Login, URL, State     string // State: running, done, failed
	Answer                       string
	Pid                          int
	Started, Ended               time.Time
}

func (j *Job) save()               { save(filepath.Join("jobs", j.ID+".json"), j) }
func (j *Job) dir(s string) string { return home("work", j.ID, s) }

func jobs() []Job {
	var out []Job
	files, _ := filepath.Glob(home("jobs", "*.json"))
	for _, f := range files {
		var j Job
		load(filepath.Join("jobs", filepath.Base(f)), &j)
		if j.State == "running" && syscall.Kill(j.Pid, 0) != nil {
			j.State = "failed"
			j.Answer = "colony was ended while it waited" // a cloud session goes on without it
		}
		out = append(out, j)
	}
	return out
}

func running() map[string]int {
	n := map[string]int{}
	for _, j := range jobs() {
		if j.State == "running" {
			n[j.Login]++
		}
	}
	return n
}

// locked lets one colony at a time choose a login, so that jobs started in the same moment spread out.
func locked(f func()) {
	os.MkdirAll(home(), 0o700)
	l, err := os.OpenFile(home("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		defer l.Close()
		syscall.Flock(int(l.Fd()), syscall.LOCK_EX)
	}
	f()
}

func git(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", args[0], s)
	}
	return s, nil
}

var word = regexp.MustCompile(`[a-z0-9]+`)

func name(task string) string {
	w := word.FindAllString(strings.ToLower(task), -1)
	s := strings.Join(w[:min(4, len(w))], "-")
	return fmt.Sprintf("%.32s-%04x", s, time.Now().UnixNano()/1000&0xffff)
}

type options struct{ on, login, model string }

// run does one task to its end and prints where it runs, then what came out.
func run(task string, o options, out io.Writer) error {
	here, _ := os.Getwd()
	repo, err := git(here, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("this folder is no git project yet, so a task cannot get a copy of its own")
	}
	j := &Job{ID: name(task), Task: task, Repo: repo, Where: o.on, State: "running", Pid: os.Getpid(), Started: time.Now()}
	j.Branch = "colony/" + j.ID
	if j.Base, err = git(repo, "rev-parse", "HEAD"); err != nil {
		return fmt.Errorf("the project has no commit yet")
	}
	if remote, _ := git(repo, "remote", "get-url", "origin"); j.Where == "" {
		j.Where = "here"
		if strings.Contains(remote, "github.com") {
			j.Where = "cloud"
		}
	}
	if s, _ := git(repo, "status", "--porcelain"); s != "" {
		fmt.Fprintf(out, "Not in the copy, because not committed: %d files\n", strings.Count(s, "\n")+1)
	}
	ls, tried := fresh(10*time.Minute), map[string]bool{}
	for {
		var l Login
		locked(func() {
			for _, x := range rank(ls, running(), time.Now()) {
				if !tried[x.Name] && (o.login == "" || o.login == x.Name) {
					l = x
					break
				}
			}
			j.Login = l.Name
			if l.Name != "" {
				j.save()
			}
		})
		if l.Name == "" {
			err = fmt.Errorf("no login has room now%s", because(err))
			break
		}
		tried[l.Name] = true
		if j.Where == "cloud" {
			err = j.cloud(l, out)
		} else {
			err = j.local(l, o.model, out)
		}
		if err == nil {
			break
		}
		fmt.Fprintf(out, "%s: %v\n", l.Name, err)
		if _, again := err.(moveOn); !again {
			break
		}
	}
	j.Ended, j.State = time.Now(), "done"
	if err != nil {
		j.State, j.Answer = "failed", err.Error()
		j.save()
		return err
	}
	j.save()
	stat, _ := git(repo, "diff", "--shortstat", j.Base, j.Branch)
	if stat == "" {
		stat = "no file changed"
	}
	fmt.Fprintf(out, "\nDone after %s, %s on login %s. Branch %s: %s\n\n%s\n", took(j), j.Where, j.Login, j.Branch, strings.TrimSpace(stat), j.Answer)
	return nil
}

func because(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

func took(j *Job) string {
	e := j.Ended
	if e.IsZero() {
		e = time.Now()
	}
	d := e.Sub(j.Started).Round(time.Second)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

// moveOn is a failure that another login may not have.
type moveOn string

func (m moveOn) Error() string { return string(m) }

const order = `%s

You work alone on this, in a copy of the project on the branch %s. Nobody can answer a question: decide it yourself and say so at the end. Commit your work on this branch and leave every other branch alone. %s`

// local runs the task on this computer. What a login that ran out has written stays in the copy, and the next one goes on from it.
func (j *Job) local(l Login, model string, out io.Writer) error {
	tree := j.dir("tree")
	text := fmt.Sprintf(order, j.Task, j.Branch, "Push nothing. Your last message is the answer: what changed, what you tried, what is open, in a few lines.")
	if _, err := os.Stat(tree); err != nil {
		if s, err := git(j.Repo, "worktree", "add", "-q", "-b", j.Branch, tree, j.Base); err != nil {
			return fmt.Errorf("%s", s)
		}
		packages(j.Repo, tree)
	} else {
		text += "\n\nSomebody began this and had to stop. Look at the files and at git status first and go on from there."
	}
	os.MkdirAll(j.dir("tmp"), 0o700)
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "auto", "--settings", shutOthers}
	if model != "" {
		args = append(args, "--model", model)
	}
	c := exec.Command("claude", args...)
	c.Dir, c.Env, c.Stdin = tree, l.env("TMPDIR="+j.dir("tmp")), strings.NewReader(text)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	log, err := os.Create(j.dir(l.Name + ".jsonl"))
	if err != nil {
		return err
	}
	defer log.Close()
	c.Stderr = log
	pipe, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		return err
	}
	stopWith(c.Process.Pid)
	fmt.Fprintf(out, "%s runs here on login %s\n", j.ID, l.Name)
	var end struct {
		Type, Result string
		IsError      bool `json:"is_error"`
		Info         struct {
			Status   string
			ResetsAt float64
		} `json:"rate_limit_info"`
	}
	answer, failed, full := "", true, false
	in := bufio.NewReader(io.TeeReader(pipe, log))
	for {
		b, err := in.ReadBytes('\n')
		end.Type = ""
		json.Unmarshal(b, &end)
		if end.Type == "rate_limit_event" && end.Info.Status == "rejected" {
			full = true
			shut(l, time.Unix(int64(end.Info.ResetsAt), 0))
		} else if end.Type == "result" {
			answer, failed = end.Result, end.IsError
		}
		if err != nil {
			break
		}
	}
	c.Wait()
	if failed && (full || answer == "") {
		return moveOn("stopped before the end" + because2(answer))
	} else if failed {
		return moveOn(answer)
	}
	j.Answer = answer
	if s, _ := git(tree, "status", "--porcelain"); s != "" {
		git(tree, "add", "-A")
		git(tree, "commit", "-q", "-m", j.Task)
	}
	git(j.Repo, "worktree", "remove", tree) // the branch stays; git refuses when something in it is not saved
	return nil
}

func because2(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

// Sandboxed sessions share one temporary folder on a computer, and one of them once deleted what lay in it.
var shutOthers = fmt.Sprintf(`{"sandbox":{"filesystem":{"denyWrite":["/private/tmp/claude-%d/s","/tmp/claude-%d/s"]}}}`, os.Getuid(), os.Getuid())

func shut(l Login, until time.Time) {
	locked(func() {
		known := map[string]Login{}
		load("usage.json", &known)
		l.Shut = until
		known[l.Name] = l
		save("usage.json", known)
	})
}

// packages gives a copy the installed packages that git does not carry. On a Mac this costs no space and almost no time.
func packages(repo, tree string) {
	how := []string{"-R", "--reflink=auto"}
	if runtime.GOOS == "darwin" {
		how = []string{"-cR"}
	}
	for _, d := range []string{"node_modules", ".venv"} {
		if _, err := git(repo, "check-ignore", "-q", d); err == nil {
			exec.Command("cp", append(how, filepath.Join(repo, d), filepath.Join(tree, d))...).Run()
		}
	}
}

var page = regexp.MustCompile(`https://claude\.ai/code/session_\w+`)

const doneMark = "Colony-Done"

// cloud opens a session of Claude Code in the cloud on this login and waits for its branch. The way back is git alone.
func (j *Job) cloud(l Login, out io.Writer) error {
	if s, err := git(j.Repo, "push", "-q", "origin", j.Base+":refs/heads/"+j.Branch); err != nil {
		return fmt.Errorf("GitHub did not take the branch: %s", s)
	}
	// `claude --cloud` looks only at the folder's remote and branch, so the copy needs no files.
	tree := j.dir("cloud")
	git(j.Repo, "fetch", "-q", "origin", j.Branch)
	if _, err := os.Stat(tree); err != nil {
		if s, err := git(j.Repo, "worktree", "add", "-q", "--no-checkout", "-b", j.Branch, tree, j.Base); err != nil {
			return fmt.Errorf("%s", s)
		}
	}
	text := fmt.Sprintf(order, j.Task, j.Branch, "Begin with `git fetch origin "+j.Branch+" && git checkout "+j.Branch+"`. Push only to this branch, after each step. When all is done, push one last empty commit to it "+
		"(`git commit --allow-empty`) whose first line is `"+doneMark+"` and whose text is your answer: what changed, what you tried, what is open, in a few lines.")
	c := exec.Command("script", "-q", "/dev/null", "claude", "--cloud", text) // it wants a terminal
	if runtime.GOOS != "darwin" {
		c = exec.Command("script", "-qec", "claude --cloud \"$COLONY_ORDER\"", "/dev/null")
	}
	c.Dir, c.Env = tree, l.env("COLONY_ORDER="+text)
	said, _ := c.CombinedOutput()
	j.URL = page.FindString(string(said))
	git(j.Repo, "worktree", "remove", "--force", tree) // it never held a file
	if j.URL == "" {
		return moveOn("the cloud did not start: " + short(string(said)))
	}
	j.save()
	fmt.Fprintf(out, "%s runs in the cloud on login %s: %s\n", j.ID, l.Name, j.URL)
	last, quiet := j.Base, time.Now()
	for {
		time.Sleep(5 * time.Second)
		s, err := git(j.Repo, "ls-remote", "origin", "refs/heads/"+j.Branch)
		if err == nil && !strings.HasPrefix(s, last) && s != "" {
			last, quiet = strings.Fields(s)[0], time.Now()
			git(j.Repo, "fetch", "-q", "origin", "+refs/heads/"+j.Branch+":refs/heads/"+j.Branch)
			if m, _ := git(j.Repo, "log", "-1", "--format=%B", last); strings.HasPrefix(m, doneMark) {
				j.Answer = strings.TrimSpace(strings.TrimPrefix(m, doneMark))
				return nil
			}
		}
		if last == j.Base && time.Since(quiet) > 10*time.Minute {
			fmt.Fprintf(out, "%s has pushed nothing for 10 minutes. It may wait for an answer: %s\n", j.ID, j.URL)
			quiet = time.Now().Add(time.Hour)
		}
	}
}

var colours = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]|\r")

func short(s string) string {
	f := strings.Fields(colours.ReplaceAllString(s, " "))
	return fmt.Sprintf("%.300s", strings.Join(f, " "))
}
