package main

import (
	"bufio"
	"cmp"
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
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Job is one task that runs beside the chat, on a branch of its own.
type Job struct {
	ID, Task, Repo, Branch, Base string
	Asked                        options
	Where, Login, URL, Answer    string
	State                        string // waiting, running, done, failed, stopped; or left, when nobody waits for it any more
	Pid                          int
	Started, Ended               time.Time
}

// options is what whoever gives a task may choose. What is empty, Colony chooses.
type options struct{ On, Login, Model string }

func (j *Job) save()        { save(filepath.Join("jobs", j.ID+".json"), j) }
func (j *Job) lock() string { return filepath.Join("jobs", j.ID+".lock") }

// jobs lists every task. One whose colony has ended, for whatever reason, no longer holds its lock.
func jobs() (out []Job) {
	files, _ := filepath.Glob(home("jobs", "*.json"))
	for _, f := range files {
		var j Job
		load(filepath.Join("jobs", filepath.Base(f)), &j)
		if j.State == "waiting" || j.State == "running" {
			if l := hold(j.lock(), syscall.LOCK_SH|syscall.LOCK_NB); l != nil {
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

// run gives a new task to a login and a place, and says what came out.
func run(task string, asked options, out io.Writer) (*Job, error) {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return nil, fmt.Errorf("this folder is no git project, so a task cannot get a copy of its own: git init, and commit once")
	}
	base, err := git(wd, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("the project has no commit yet")
	}
	j := &Job{ID: name(task), Task: task, Asked: asked, Repo: repo, Base: base, Where: asked.On, Started: time.Now()}
	j.Branch = "colony/" + j.ID
	if j.Where == "" && github(repo) {
		j.Where = "cloud"
	}
	if s, _ := git(wd, "status", "--porcelain"); s != "" {
		fmt.Fprintf(out, "%s starts from the last commit, without %d changed files\n", j.ID, strings.Count(s, "\n")+1)
	}
	return j, j.do(out)
}

// do brings a task to its end: a new one from the start, one that ended early from where it stood.
func (j *Job) do(out io.Writer) error {
	if j.State == "done" || j.State == "waiting" || j.State == "running" {
		return fmt.Errorf("%s is %s", j.ID, j.State)
	}
	defer hold(j.lock(), syscall.LOCK_EX).Close()
	watch()
	j.State, j.Pid, j.Ended = "waiting", os.Getpid(), time.Time{}
	j.save()
	err := j.try(out)
	j.finish(err, out)
	return err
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

// elsewhere is a failure that another login may not have.
type elsewhere string

func (e elsewhere) Error() string { return string(e) }

// try gives the task to a login, and to the next one when that one has no room after all.
func (j *Job) try(out io.Writer) (err error) {
	tried := map[string]bool{}
	if j.URL != "" { // its cloud session may have gone on without us
		j.State = "running"
		j.save()
		if err = j.wait(Login{Name: j.Login}); err == nil {
			return nil
		}
		tried[j.Login] = true
	}
	for {
		if err != nil {
			if !errors.As(err, new(elsewhere)) {
				return err
			}
			if ending.Load() {
				select {} // the program ends here, and nothing new may begin
			}
			fmt.Fprintf(out, "%s: login %s: %v\n", j.ID, j.Login, err)
			j.State = "waiting" // it gives its place to others while it looks for a new one
			j.save()
		}
		l, p, none := j.pick(tried)
		if none != nil && err != nil {
			return fmt.Errorf("%v. The last one: %v. `colony again %s` goes on from there", none, err, j.ID)
		} else if none != nil {
			return none
		}
		tried[l.Name] = true
		if j.Where == "cloud" {
			err = j.cloud(l, out)
		} else {
			err = j.work(l, p, out)
		}
		if err == nil {
			return nil
		}
	}
}

// pick waits until a login and a place are free and takes them.
func (j *Job) pick(tried map[string]bool) (l Login, p Place, err error) {
	for ; ; time.Sleep(3 * time.Second) {
		ls, c := logins(10*time.Minute), config()
		if len(ls) == 0 {
			return l, p, fmt.Errorf("Colony knows no login yet: colony setup")
		}
		if j.Where == "" { // no GitHub: the least busy computer
			_, at := running()
			p = freest(c.Computers, at)
		} else if j.Where != "cloud" {
			if p, err = named(j.Where, c.Computers); err != nil {
				return l, p, err
			}
		}
		full := false
		locked(func() {
			on, at := running()
			if full = p.Name == "here" && at["here"] >= slots; full {
				return
			}
			for _, x := range rank(ls, on, time.Now()) {
				if tried[x.Name] || j.Asked.Login != "" && j.Asked.Login != x.Name {
					continue
				}
				if on[x.Name] >= c.Most {
					full = true
					continue
				}
				l, full = x, false
				j.Login, j.Where, j.State = x.Name, cmp.Or(p.Name, j.Where), "running"
				j.save()
				return
			}
		})
		if l.Name != "" {
			return l, p, nil
		} else if !full {
			return l, p, fmt.Errorf("no login has room for this now; `colony where` shows when")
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

// finish writes down how a task ended and says what came out.
func (j *Job) finish(err error, out io.Writer) {
	j.Ended, j.State = time.Now(), "done"
	if err != nil {
		if j.State = "failed"; j.URL != "" {
			j.State = "left" // its cloud session is still there
		}
		if j.save(); j.Answer != "" {
			fmt.Fprintf(out, "\n%s\n", j.Answer) // its work did not come home, but this did
		}
		return
	}
	j.save()
	came, err := git(j.Repo, "diff", "--shortstat", j.Base+"..."+j.Branch)
	if err == nil && came == "" {
		came, err = "no file changed", j.drop()
	} else {
		came = "branch " + j.Branch + ": " + came
	}
	if err != nil {
		came += " (" + err.Error() + ")"
	}
	fmt.Fprintf(out, "\n%s is done after %s (%s, login %s), %s\n\n%s\n", j.ID, j.took(), j.Where, j.Login, came, j.Answer)
}

func (j *Job) took() time.Duration {
	end := j.Ended
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(j.Started).Round(time.Second)
}

// drop removes a task's copy and its branches, here and on GitHub. A copy with work that is not committed stops it.
func (j *Job) drop() error {
	if p, err := named(j.Where, config().Computers); err == nil {
		if err := p.clean(j); err != nil {
			return err
		}
	}
	if _, err := git(j.Repo, "rev-parse", "-q", "--verify", "refs/heads/"+j.Branch); err == nil {
		if _, err := git(j.Repo, "branch", "-D", j.Branch); err != nil {
			return err
		}
	}
	if j.Where != "cloud" {
		return nil
	}
	there, err := git(j.Repo, "ls-remote", "origin", "refs/heads/colony/"+j.ID+"*") // one for each login that worked on it
	if refs := regexp.MustCompile(`refs/\S+`).FindAllString(there, -1); len(refs) > 0 {
		_, err = git(j.Repo, append([]string{"push", "-q", "--no-verify", "origin", "--delete"}, refs...)...)
	}
	return err
}

// stop ends a task that somebody waits for.
func (j *Job) stop(out io.Writer) error {
	if j.State != "running" && j.State != "waiting" {
		return fmt.Errorf("%s is %s", j.ID, j.State)
	}
	if err := syscall.Kill(j.Pid, syscall.SIGTERM); err != nil {
		return err
	}
	defer hold(j.lock(), syscall.LOCK_EX).Close() // now its colony has ended
	if now, err := find(j.ID); err != nil || now.State == "done" {
		return err
	}
	j.Ended, j.State = time.Now(), "stopped"
	j.save()
	if j.URL != "" {
		fmt.Fprintln(out, "Colony no longer waits for it. The cloud session itself goes on until you end it: "+j.URL)
	}
	return nil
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

const goOn = "\n\nSomebody began this and had to stop. Look at git log, git status and the files first, and go on from there."

// work does the task with a second Claude Code on one of the person's computers. What a login that ran out has written
// stays in the copy, and the next login goes on from it.
func (j *Job) work(l Login, p Place, out io.Writer) error {
	text := fmt.Sprintf(order, j.Task, j.Branch, "Push nothing. Your last message is the answer: what changed, what you tried, what is open, in a few lines.")
	if _, err := p.sh("test -d " + quote(p.tree(j))); err == nil {
		p.end(j) // whoever began it may still write there
		text += goOn
	} else if err := p.copy(j); err != nil {
		return err
	}
	line := fmt.Sprintf("cd %s && mkdir -p ../tmp && echo $$ > ../pid && %sTMPDIR=%s exec %s", quote(p.tree(j)), l.there(p), quote(p.work(j, "tmp")),
		quote("claude", "-p", "--output-format", "stream-json", "--verbose", "--permission-mode", config().Mode, "--model", j.model()))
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
	workers.Store(j, p)
	defer workers.Delete(j)
	if err := c.Start(); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s runs (%s, login %s)\n", j.ID, p.Name, l.Name)
	answer, failed := l.listen(io.TeeReader(pipe, log))
	c.Wait()
	if failed {
		return elsewhere("stopped before the end: " + short(answer))
	}
	j.Answer = answer
	return p.back(j)
}

func (j *Job) model() string { return cmp.Or(j.Asked.Model, config().Model) }

var (
	workers sync.Map // the tasks at work on computers, each with its Place
	ending  atomic.Bool
)

// watch ends the workers together with us, also when somebody presses Ctrl-C or closes the chat.
var watch = sync.OnceFunc(func() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-c
		ending.Store(true)
		var wait sync.WaitGroup
		workers.Range(func(j, p any) bool {
			wait.Go(func() { p.(Place).end(j.(*Job)) })
			return true
		})
		wait.Wait()
		os.Exit(130)
	}()
})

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

const mark = "Colony-Done"

// cloud opens a session of Claude Code in the cloud and waits for its branch. Everything comes back through git.
func (j *Job) cloud(l Login, out io.Writer) error {
	branch, from, more := j.Branch, j.Base, ""
	if j.URL != "" { // the login before this one ran out; its session may wake up again, so this one gets its own branch
		branch, from, more = j.Branch+"-2", "refs/remotes/origin/"+j.Branch, goOn
	}
	text := fmt.Sprintf(order, j.Task, branch, "Begin with `git fetch origin "+branch+" && git checkout "+branch+"`. "+
		"Push to this branch after each step. When all is done, push one last empty commit to it (`git commit --allow-empty`): "+
		"its first line is `"+mark+"`, then an empty line, then your answer: what changed, what you tried, what is open, in a few lines."+more)
	if err := l.trust(j.Repo); err != nil {
		return elsewhere(err.Error())
	}
	if err := j.push(from, branch); err != nil {
		return fmt.Errorf("GitHub did not take the branch: %w", err)
	}
	said := l.terminal(j.Repo, j.model(), text)
	url := page.FindString(said)
	if url == "" {
		git(j.Repo, "push", "-q", "--no-verify", "origin", "--delete", "refs/heads/"+branch)
		return elsewhere("the cloud did not start: " + short(said))
	}
	j.Branch, j.URL = branch, url
	j.save()
	fmt.Fprintf(out, "%s runs (cloud, login %s): %s\n", j.ID, l.Name, j.URL)
	return j.wait(l)
}

// push takes turns: when several tasks start from work that GitHub does not have yet, only the first one uploads it.
func (j *Job) push(from, branch string) error {
	if l := hold("git.lock", syscall.LOCK_EX); l != nil {
		defer l.Close()
	}
	_, err := git(j.Repo, "-c", "http.postBuffer=200000000", "push", "-q", "--no-verify", "origin", from+":refs/heads/"+branch)
	return err
}

var page = regexp.MustCompile(`https://claude\.ai/code/session_\w+`)

// terminal runs `claude --cloud`, which wants a terminal, and returns what it says. A question ends it, as
// nobody is there to answer.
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
	return codes.ReplaceAllString(said, " ")
}

var patience, look, fresh = 2 * time.Hour, 5 * time.Second, time.Minute

// wait looks at the branch on GitHub every few seconds until the last commit says that all is done.
func (j *Job) wait(l Login) error {
	last, since, asked := "", time.Now(), time.Now()
	for ; ; time.Sleep(look) {
		s, _ := git(j.Repo, "ls-remote", "origin", "refs/heads/"+j.Branch)
		if at, _, ok := strings.Cut(s, "\t"); ok && at != last {
			if _, err := git(j.Repo, "fetch", "-q", "origin", "+refs/heads/"+j.Branch+":refs/remotes/origin/"+j.Branch); err == nil {
				last, since = at, time.Now()
				if m, _ := git(j.Repo, "log", "-1", "--format=%B", at); strings.HasPrefix(m, mark) {
					return j.home(at, m)
				}
			}
		}
		if time.Since(since) > patience {
			return fmt.Errorf("it has pushed nothing for %v and may wait for an answer. See %s, answer with `colony tell %s \"...\"`, wait on with `colony again %[3]s`",
				patience, j.URL, j.ID)
		}
		if time.Since(asked) > patience/4 && time.Since(since) > patience/4 {
			if asked = time.Now(); l.empty() {
				return elsewhere("has nothing left, so its cloud session stands still")
			}
		}
	}
}

// home takes the answer out of the last commit from the cloud and gives the work a branch here.
func (j *Job) home(at, message string) error {
	answer, _, _ := strings.Cut(message, "\n\nCo-Authored-By:")
	j.Answer = strings.TrimSpace(strings.TrimPrefix(answer, mark))
	if _, err := git(j.Repo, "diff", "--quiet", at+"^", at); err == nil {
		at += "^" // it is empty, as it should be, so the branch goes without it
	}
	if _, err := git(j.Repo, "branch", "-f", j.Branch, at); err != nil {
		return fmt.Errorf("the work is on GitHub in %s, but the branch here cannot follow: %w", j.Branch, err)
	}
	return nil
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
