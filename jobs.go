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
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Job struct {
	ID, Task, Repo, Branch, Base string
	Asked                        options
	Where, Login, URL, Answer    string // Where is here, cloud, or the name of another computer; Login is the id of an account
	State                        string // waiting, running, done, failed, stopped; or left, when nobody waits for it any more
	Order                        string // the ref of the order to do it, while another computer does it for us or we do it for another
	Pid                          int
	Started, Began, Ended        time.Time // given, first at work, at its end
	Tried                        []string  // the ids of the accounts it was on, the last one last
	Changed, Why                 string    // what git says of its work, or why there is none
	Spent                        spent
	Away                         time.Duration `json:",omitempty"` // of its time, how long this computer slept or nobody was at work on it here
	Week                         [2]float64    // percent left of its account's week at the start and the end; both zero when that says nothing
	Steps                        []step        `json:",omitempty"`
	ended                        time.Time     // when the last commit was made that says so, elsewhere
}

// options is what whoever gives a task may choose. What is empty, Colony chooses. Once is for a check, which says what
// went wrong instead of trying again.
type options struct {
	On, Login, Model string
	Once             bool `json:",omitempty"`
	Kept             bool `json:",omitempty"` // it may use what the person keeps free
}

func (j *Job) lock() string { return filepath.Join("jobs", j.ID+".lock") }
func (j *Job) away() bool   { return j.Where != "here" && j.Where != "cloud" }
func (j *Job) lent() bool   { return j.Where == "here" && j.Order != "" }

func (j *Job) save() {
	if err := save(filepath.Join("jobs", j.ID+".json"), j); err != nil {
		fmt.Fprintf(os.Stderr, "%s: what is known of it could not be saved: %v\n", j.ID, err)
	}
}

func (j *Job) place() string {
	if j.Login == "" {
		return j.Where
	}
	name, _ := labels()
	return j.Where + ", account " + name(j.Login)
}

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
	j := &Job{ID: name(task), Task: task, Asked: asked, Repo: repo, Base: base, Started: time.Now()}
	j.Branch = "colony/" + j.ID
	if j.Where, err = destination(repo, asked); err != nil {
		return nil, err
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
	began := time.Now()
	if last := j.quiet(); !last.IsZero() {
		j.Away += began.Sub(last)
	}
	j.State, j.Pid, j.Ended = "waiting", os.Getpid(), time.Time{}
	j.save()
	err := j.try(out)
	if j.Where == "here" {
		j.Away += slept(began, time.Now())
	}
	j.share()
	j.finish(err, out)
	j.remember()
	return err
}

// slept says how long the computer slept between two times. Go counts the time between them without the sleep, but not
// between their dates.
func slept(from, to time.Time) time.Duration {
	if s := to.Round(0).Sub(from.Round(0)) - to.Sub(from); s > time.Second {
		return s
	}
	return 0
}

// quiet is when a task here that somebody goes on with was last at work.
func (j *Job) quiet() (last time.Time) {
	if j.Where != "here" {
		return last // elsewhere it may have gone on
	}
	logs, _ := filepath.Glob(home("jobs", j.ID+".*.jsonl"))
	for _, f := range logs {
		if i, err := os.Stat(f); err == nil && i.ModTime().After(last) {
			last = i.ModTime()
		}
	}
	return last
}

// share notes what its account had left when it began and has left now.
func (j *Job) share() {
	if j.Week[0] == 0 || len(j.Tried) != 1 {
		j.Week = [2]float64{}
		return
	}
	for _, l := range logins(time.Since(j.Began)) {
		if l.ID == j.Login && l.Week <= j.Week[0] && l.Read.After(j.Began) { // else a new week has begun
			j.Week[1] = l.Week
			return
		}
	}
	j.Week = [2]float64{}
}

// destination is where a task goes: where the person says, else to the cloud when the project is on GitHub, else here,
// and to another computer when this one is full.
func destination(repo string, asked options) (string, error) {
	on := asked.On
	_, at := running()
	if on == "here" || on == "cloud" {
		return on, nil
	} else if on == "" && github(repo) {
		return "cloud", nil
	} else if on == "" && (at["here"] < places() || asked.Login != "") { // the account is one of this computer
		return "here", nil
	}
	others, err := computers(repo)
	for _, c := range others {
		if strings.HasPrefix(c.Name, on) && (on != "" || c.awake()) {
			return c.Name, nil
		}
	}
	if on == "" {
		return "here", nil
	}
	return "", cmp.Or(err, fmt.Errorf("no computer called %q does tasks for this project; `colony where` shows them, `colony computer` adds one", on))
}

func github(repo string) bool { return strings.Contains(address(repo), "github.com") }

// elsewhere is a failure that another account may not have. The same account may go on too when its limit is over, and once
// more when its session just went quiet.
type elsewhere struct {
	why          string
	limit, quiet bool
}

func (e elsewhere) Error() string { return e.why }

// try gives the task to an account, and to the next one when that one has no room after all.
func (j *Job) try(out io.Writer) (err error) {
	if j.away() {
		return j.follow(out)
	}
	tried, quiet := map[string]bool{}, 0
	if j.URL != "" { // its cloud session may have gone on without us
		j.State = "running"
		j.save()
		if err = j.wait(Login{ID: j.Login}); err == nil {
			return nil
		}
	}
	for {
		if err != nil {
			var e elsewhere
			if !errors.As(err, &e) || j.Asked.Once {
				return err
			}
			if e.quiet {
				quiet++
			}
			tried[j.Login] = !e.limit && (!e.quiet || quiet > 1)
			if ending.Load() {
				select {} // the program ends here, and nothing new may begin
			}
			name, _ := labels()
			fmt.Fprintf(out, "%s: account %s: %v\n", j.ID, name(j.Login), err)
			j.State = "waiting" // it gives its place to others while it looks for a new one
			j.save()
		}
		l, none := j.pick(tried, out)
		if halted(j.ID) {
			return errStopped
		} else if none != nil && err != nil {
			return fmt.Errorf("%v. The last one: %v. `colony again %s` goes on from there", none, err, j.ID)
		} else if none != nil {
			return none
		}
		if j.Where == "cloud" {
			err = j.cloud(l, out)
		} else {
			err = j.work(l, out)
		}
		if err == nil {
			return nil
		}
	}
}

// pick waits until an account and a place on this computer are free and takes them. A task that has begun also waits for
// the next five hours of an account; a new one says at once that there is no room.
func (j *Job) pick(tried map[string]bool, out io.Writer) (l Login, err error) {
	begun, said := j.URL != "" || there(j.tree()), time.Time{}
	for ; !halted(j.ID); time.Sleep(3 * time.Second) {
		ls, c := logins(10*time.Minute), config()
		if len(ls) == 0 {
			return l, fmt.Errorf("Colony knows no account yet: colony setup")
		}
		full, next := false, time.Time{}
		locked(func() {
			on, at := running()
			if full = j.Where == "here" && at["here"] >= places(); full {
				return
			}
			ls, next = j.fit(ls, tried, on)
			for _, x := range ls {
				if on[x.ID] >= c.Most {
					full = true
					continue
				}
				l, full = x, false
				j.Login, j.State = x.ID, "running"
				j.Tried = append(j.Tried, x.ID)
				if j.Began.IsZero() {
					j.Began, j.Week[0] = time.Now(), x.Week
				}
				j.save()
				return
			}
		})
		if l.ID != "" {
			return l, nil
		} else if !full && !begun {
			kept := ""
			if slices.ContainsFunc(c.Logins, func(l Login) bool { return l.Keep > 0 }) && !j.Asked.Kept {
				kept = ". When the person allows it, --use-kept takes what they keep free"
			}
			return l, fmt.Errorf("no account has room for this now; `colony where` shows when%s", kept)
		} else if !full && next.IsZero() {
			return l, fmt.Errorf("no account can go on with this now")
		} else if !full && !next.Equal(said) {
			said = next
			fmt.Fprintf(out, "%s waits until %s, when an account has room again\n", j.ID, next.Local().Format("15:04"))
		}
	}
	return l, nil
}

// fit gives the accounts that can take the task now, the best first, and when the next one gets room in the coming hours.
func (j *Job) fit(ls []Login, tried map[string]bool, on map[string]int) (_ []Login, next time.Time) {
	now := time.Now()
	if j.Asked.Kept {
		ls = whole(ls)
	}
	ls = slices.DeleteFunc(slices.Clone(ls), func(x Login) bool {
		return tried[x.ID] || j.Asked.Login != "" && j.Asked.Login != x.ID
	})
	for _, x := range ls {
		if at := x.back(now); at.After(now) && at.Sub(now) < 5*time.Hour && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return rank(ls, on, now), next
}

func (j *Job) finish(err error, out io.Writer) {
	j.Ended, j.State = time.Now().Round(0), "done" // by its date, as Away counts the sleep
	if j.ended.After(j.Began) && j.ended.Before(j.Ended) {
		j.Ended = j.ended
	}
	if j.Changed, j.Why = "", ""; err != nil {
		j.Why = short(err.Error())
		if j.State = "failed"; errors.Is(err, errStopped) {
			j.State = "stopped"
		} else if j.URL != "" || j.away() && j.Order != "" {
			j.State = "left" // it may still go on there
		}
		if j.save(); j.Answer != "" {
			fmt.Fprintf(out, "\n%s\n", j.Answer) // its work did not come home, but this did
		}
		return
	}
	came, err := git(j.Repo, "diff", "--shortstat", j.Base+"..."+j.Branch)
	j.Changed, j.Steps = came, j.steps()
	j.save()
	if err == nil && came == "" {
		came, err = "no file changed", j.drop()
	} else {
		came = "branch " + j.Branch + ": " + came
	}
	if err != nil {
		came += " (" + err.Error() + ")"
	}
	fmt.Fprintf(out, "\n%s is done after %s (%s), %s\n\n%s\n", j.ID, j.took(), j.place(), came, j.Answer)
}

func (j *Job) took() time.Duration {
	end := j.Ended
	if end.IsZero() {
		end = time.Now()
	}
	return max(0, end.Sub(j.Started)-j.Away).Round(time.Second)
}

// drop removes a task's copy and its branches, everywhere. A copy here with work that is not committed stops it.
func (j *Job) drop() error {
	if j.Where == "here" {
		if err := j.clean(); err != nil {
			return err
		}
	} else if j.away() && j.State != "done" {
		if err := cmp.Or(j.over(), j.send("drop", "")); err != nil {
			return err
		}
	}
	if j.Where == "cloud" {
		if late, err := j.late(); err != nil {
			return err
		} else if late != "" {
			return fmt.Errorf("a session that was given up has gone on after all: its work is on GitHub in %s. "+
				"Look at it, and when nobody needs it: git push origin --delete %[1]s", late)
		}
		j.leave(j.Branch)
	}
	if _, err := git(j.Repo, "rev-parse", "-q", "--verify", "refs/heads/"+j.Branch); err == nil {
		if _, err := git(j.Repo, "branch", "-D", j.Branch); err != nil {
			return err
		}
	}
	if j.Where == "here" {
		return nil
	}
	left, err := git(j.Repo, "ls-remote", "origin", "refs/heads/colony/"+j.ID+"*") // one for each account that worked on it
	if refs := regexp.MustCompile(`refs/\S+`).FindAllString(left, -1); len(refs) > 0 {
		err = push(j.Repo, append([]string{"origin", "--delete"}, refs...)...)
	}
	return err
}

// late names the branch of an earlier session of a cloud task that holds work which the last one does not have.
func (j *Job) late() (string, error) {
	if err := fetch(j.Repo, "work", 0, "--prune", work); err != nil {
		return "", err
	}
	last := "refs/heads/" + j.Branch
	for _, other := range []string{"refs/remotes/origin/" + j.Branch, j.Base} { // merged and gone, here or on GitHub too
		if _, err := git(j.Repo, "rev-parse", "-q", "--verify", last); err != nil {
			last = other
		}
	}
	all, err := git(j.Repo, "for-each-ref", "--format=%(refname:lstrip=3)", "--no-merged", last, "refs/remotes/origin/colony/"+j.ID, "refs/remotes/origin/colony/"+j.ID+"-2*")
	for _, b := range strings.Fields(all) {
		if _, err := git(j.Repo, "diff", "--quiet", last+"...origin/"+b); err != nil {
			return b, nil
		}
	}
	return "", err
}

func (j *Job) stop(out io.Writer) error {
	if j.State != "running" && j.State != "waiting" && !(j.away() && j.Order != "") {
		return fmt.Errorf("%s is %s", j.ID, j.State)
	}
	if j.State != "left" {
		if err := syscall.Kill(j.Pid, syscall.SIGTERM); err != nil {
			return err
		}
	}
	defer hold(j.lock(), syscall.LOCK_EX).Close() // now its colony has ended
	now, err := find(j.ID)
	if err != nil || now.State == "done" {
		return err
	}
	*j = *now
	if err := j.over(); err != nil {
		return err
	}
	j.Ended, j.State = time.Now(), "stopped"
	j.save()
	j.remember()
	if j.away() {
		fmt.Fprintf(out, "%s ends it and keeps what is there; `colony again %s` goes on with it\n", j.Where, j.ID)
	} else if j.URL != "" {
		fmt.Fprintln(out, "Colony no longer waits for it. The cloud session itself goes on until you end it: "+j.URL)
	}
	return nil
}

func (j *Job) forget() {
	files, _ := filepath.Glob(home("jobs", j.ID+".*"))
	for _, f := range files {
		os.Remove(f)
	}
}

const assignment = `%s

You work alone on this, in a copy of the project on the branch %s. Nobody can answer a question: decide it yourself and say so at the end. Commit your work on this branch and leave every other branch alone. Open no issue and no pull request: whoever gave you this does that. %s`

const goOn = "\n\nSomebody began this and had to stop. Look at git log, git status and the files first, and go on from there."

// work does the task with a second Claude Code on this computer. What an account that ran out has written stays in the
// copy, and the next account goes on from it.
func (j *Job) work(l Login, out io.Writer) error {
	begun := there(j.tree())
	if begun {
		j.end() // whoever began it may still write there
	} else if b, err := j.copy(); err != nil {
		return err
	} else {
		begun = b
	}
	line := fmt.Sprintf("cd %s && mkdir -p ../tmp && echo $$ > ../pid && TMPDIR=%s exec %s", quote(j.tree()), quote(j.dir("tmp")),
		quote("claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-mode", config().Mode, "--model", j.model()))
	c := exec.Command("sh", "-c", line)
	c.Env, c.WaitDelay = l.env(), 5*time.Second // what it started may outlive it and keep its output open
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	log, err := os.Create(home("jobs", j.ID+"."+l.ID+".jsonl"))
	if err != nil {
		return err
	}
	defer log.Close()
	c.Stderr = log
	pipe, _ := c.StdoutPipe()
	in, _ := c.StdinPipe()
	workers.Store(j.ID, in)
	defer workers.Delete(j.ID)
	began := time.Now()
	if err := c.Start(); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s runs (%s)\n", j.ID, j.place())
	text := fmt.Sprintf(assignment, j.Task, j.Branch, "Push nothing. Your last message is the answer: what changed, what you tried, what is open, in a few lines.")
	if said, _ := os.ReadFile(j.dir("said")); len(said) > 0 {
		text += "\n\nSince then the person has said:\n" + string(said)
	}
	if begun {
		text += goOn
	}
	say(in, text)
	ended, inbox := make(chan struct{}), sync.WaitGroup{}
	inbox.Go(func() { j.inbox(ended) })
	answer, used, failed := l.listen(io.TeeReader(pipe, log), in)
	close(ended)
	inbox.Wait()
	c.Wait()
	j.Spent = j.Spent.plus(used) // on top of the account before
	if failed {
		now := l.latest(10 * time.Minute)
		if l.Keep > 0 && now.low(time.Now()) {
			return elsewhere{why: l.reached(), limit: true}
		}
		return elsewhere{why: "stopped before the end: " + short(answer), limit: now.Refused.After(began)}
	}
	j.Answer = answer
	return j.back()
}

// reached is why a task leaves an account that has more left than nothing.
func (l Login) reached() string {
	return fmt.Sprintf("has only the %.0f%% left that you keep free", l.Keep)
}

// say gives a message to a Claude Code that reads them one line at a time, also while it works.
func say(to io.Writer, text string) error {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]string{"role": "user", "content": text}})
	_, err := to.Write(append(b, '\n'))
	return err
}

// hear passes a message on to a task that is at work, and keeps it for an account that goes on with the task later. The
// Claude Code there reads it after the step it is at, and an error says that it has ended.
func (j *Job) hear(text string) error {
	if f, err := os.OpenFile(j.dir("said"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "- %s\n", text)
		f.Close()
	}
	if in, ok := workers.Load(j.ID); ok {
		return say(in.(io.Writer), text)
	}
	return nil
}

// inbox passes on what post leaves beside the record of a task. Only the colony that started a Claude Code can write to
// it, and tell is another one.
func (j *Job) inbox(ended chan struct{}) {
	for {
		files, _ := filepath.Glob(home("jobs", j.ID+".*.msg")) // in the order in which they came
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil || j.hear(string(b)) != nil {
				return // it stays, so post sees that nobody has read it
			}
			os.Remove(f)
		}
		select {
		case <-ended:
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// post leaves a message for the inbox and waits until it is read, so that nobody believes in one that came too late.
func (j *Job) post(text string) error {
	f := home("jobs", fmt.Sprintf("%s.%d.msg", j.ID, time.Now().UnixNano()))
	if err := os.WriteFile(f+".new", []byte(text), 0o600); err != nil {
		return err
	} else if err := os.Rename(f+".new", f); err != nil {
		return err
	}
	for range 100 {
		now, err := find(j.ID)
		if !there(f) {
			return nil
		} else if err != nil || now.State != "running" && now.State != "waiting" {
			os.Remove(f)
			return fmt.Errorf("the message did not arrive: %s has ended", j.ID)
		} else if now.State == "waiting" { // the next account reads it when it begins
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s has not taken the message yet; it does when it can", j.ID)
}

func (j *Job) model() string { return cmp.Or(j.Asked.Model, config().Model) }

var (
	workers    sync.Map // the tasks at work on this computer, each with the input of its Claude Code
	ending     atomic.Bool
	errStopped = errors.New("it was stopped")
)

// watch ends the workers together with us, also when somebody presses Ctrl-C or closes the chat.
var watch = sync.OnceFunc(func() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-c
		ending.Store(true)
		var wait sync.WaitGroup
		workers.Range(func(id, _ any) bool {
			wait.Go((&Job{ID: id.(string)}).end)
			return true
		})
		wait.Wait()
		os.Exit(130)
	}()
})

// listen follows what a Claude Code writes and returns its last words. An account that is refused gets no work until then.
// After an answer it gets no more messages, and ends when it has answered those that came before. When no more is left
// than the person keeps free, it is told to stop; then it still says what it has used.
func (l Login) listen(r io.Reader, input io.WriteCloser) (answer string, used spent, failed bool) {
	failed = true
	in := bufio.NewReader(r)
	open, idle, last, commands := map[string]bool{}, false, time.Now(), time.Duration(0)
	defer func() { used.Commands = commands }()
	for {
		b, err := in.ReadBytes('\n')
		var e struct {
			Type, Result string
			Models       map[string]struct {
				InputTokens, OutputTokens, CacheReadInputTokens, CacheCreationInputTokens int64
				CostUSD                                                                   float64
			} `json:"modelUsage"`
			IsError bool `json:"is_error"`
			Subtype string
			Message struct{ Content json.RawMessage }
			Limit   struct {
				Status   string
				ResetsAt int64
				Windows  map[string]struct {
					Utilization float64
					ResetsAt    int64
				} `json:"unifiedWindows"`
			} `json:"rate_limit_info"`
		}
		json.Unmarshal(b, &e)
		if now := time.Now(); idle || len(open) > 0 {
			commands, last = commands+now.Sub(last), now
		} else {
			last = now
		}
		idle = e.Type == "result" || idle && e.Type != "assistant" && e.Subtype != "thinking_tokens" // it waits for what runs behind it
		var parts []struct {
			Type, ID string
			Of       string `json:"tool_use_id"`
		}
		json.Unmarshal(e.Message.Content, &parts)
		for _, p := range parts {
			if p.Type == "tool_use" {
				open[p.ID] = true
			} else if p.Type == "tool_result" {
				delete(open, p.Of)
			}
		}
		switch {
		case e.Type == "result":
			answer, failed = e.Result, e.IsError
			used = spent{} // each result counts from the start
			most := -1.0
			for name, m := range e.Models {
				used = used.plus(spent{Cost: m.CostUSD, In: m.InputTokens + m.CacheCreationInputTokens, Cached: m.CacheReadInputTokens, Out: m.OutputTokens})
				if m.CostUSD > most {
					most, used.Model = m.CostUSD, name
				}
			}
			input.Close()
		case e.Type == "rate_limit_event" && e.Limit.Status == "rejected":
			l.refuse(time.Unix(e.Limit.ResetsAt, 0))
		case e.Type == "rate_limit_event" && l.Keep > 0 && len(e.Limit.Windows) > 1:
			five, week := e.Limit.Windows["five_hour"], e.Limit.Windows["seven_day"]
			l.Five, l.FiveReset = 100-math.Round(100*five.Utilization), time.Unix(five.ResetsAt, 0)
			l.Week, l.WeekReset, l.Read = 100-math.Round(100*week.Utilization), time.Unix(week.ResetsAt, 0), time.Now()
			if l.low(l.Read) {
				l.note(l.Usage)
				io.WriteString(input, `{"type":"control_request","request_id":"stop","request":{"subtype":"interrupt"}}`+"\n")
			}
		}
		if err != nil {
			return answer, used, failed
		}
	}
}

const (
	mark = "Colony-Done"
	work = "+refs/heads/colony/*:refs/remotes/origin/colony/*"
)

// cloud opens a session of Claude Code in the cloud and waits for its branch. Everything comes back through git.
func (j *Job) cloud(l Login, out io.Writer) error {
	branch, from, more := j.Branch, j.Base, ""
	if j.URL != "" { // the account before this one ran out; its session may wake up again, so this one gets its own branch
		if _, done, err := j.came(); done { // it did
			return err
		}
		branch, from, more = j.Branch+"-2", "refs/remotes/origin/"+j.Branch, goOn
	}
	text := fmt.Sprintf(assignment, j.Task, branch, "The cloud begins on a branch of its own, so first run "+
		"`git fetch origin "+branch+" && git checkout "+branch+"`. Push to this branch after each step. "+
		"When all is done, push one last empty commit to it (`git commit --allow-empty`): "+
		"its first line is `"+mark+"`, then an empty line, then your answer: what changed, what you tried, what is open, in a few lines. "+
		"End its message with an empty line and what this command prints, which counts your tokens and shows no text; leave it out if it fails: `"+counts+"` "+
		"Nobody reads this session: the task ends with that commit on this branch and with nothing else, also when no file changed. "+
		"So push it yourself, whatever way this project has of its own to hand out work or to end it."+more)
	if err := l.trust(j.Repo); err != nil {
		return elsewhere{why: err.Error()}
	}
	if err := push(j.Repo, "origin", from+":refs/heads/"+branch); err != nil {
		return fmt.Errorf("GitHub did not take the branch: %w", err)
	}
	if err := j.stand(branch, from); err != nil {
		return err
	}
	said := l.terminal(j.tree(), j.model(), text)
	j.leave(branch)
	url := page.FindString(said)
	if url == "" {
		push(j.Repo, "origin", "--delete", "refs/heads/"+branch)
		return elsewhere{why: "the cloud did not start: " + short(said)}
	}
	j.Branch, j.URL = branch, url
	j.save()
	fmt.Fprintf(out, "%s runs (%s): %s\n", j.ID, j.place(), j.URL)
	return j.wait(l)
}

var page = regexp.MustCompile(`https://claude\.ai/code/session_\w+`)

// terminal runs `claude --cloud`, which wants a terminal, and returns what it says. A question ends it, as
// nobody is there to answer.
func (l Login) terminal(dir, model, text string) string {
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()
	c := exec.CommandContext(ctx, "script", "-q", "/dev/null", "claude", "--model", model, "--cloud="+text)
	if runtime.GOOS != "darwin" {
		c = exec.CommandContext(ctx, "script", "-qec", `claude --model "$COLONY_MODEL" --cloud="$COLONY_ORDER"`, "/dev/null")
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

var patience, silence, look, fresh = 2 * time.Hour, 10 * time.Minute, 5 * time.Second, time.Minute

// wait looks at the branch on GitHub every few seconds until the last commit says that all is done. Claude Code does not
// tell what a cloud session is doing, so one that has pushed nothing for a while gets a message that asks for that commit,
// and one more every half hour: it may have stood still at a limit that is over. A session that stays quiet for too
// long waits for an answer that nobody gives, and a new one goes on from what it has pushed.
func (j *Job) wait(l Login) error {
	last, since, asked, told, rests := "", time.Now(), time.Now(), time.Time{}, 0
	counted, leaving := time.Now(), time.Time{}
	for ; ; time.Sleep(look) {
		at, done, err := j.came()
		if done {
			return err
		} else if !leaving.IsZero() && (at != last || time.Since(leaving) > silence) {
			return elsewhere{why: l.reached(), limit: true}
		} else if at != last {
			last, since, told, rests = at, time.Now(), time.Time{}, 0
		}
		if l.Keep > 0 && leaving.IsZero() && time.Since(counted) > silence/2 { // nothing else tells what the cloud uses
			if counted = time.Now(); l.latest(silence/2).low(counted) && j.tell("Stop here: this account may not be used further. "+
				"Commit what you have, push it to the branch "+j.Branch+" now, and then do nothing more. Somebody else goes on from there.") == nil {
				leaving = time.Now()
				continue
			}
		}
		if time.Since(since) > silence && time.Since(told) > patience/4 {
			told = time.Now()
			j.tell(fmt.Sprintf("Nothing has come to the branch %s for %v. If all is done, push the last empty commit to exactly this branch now, "+
				"with `%s` as its first line and then your answer. If not, push what you have and go on.", j.Branch, time.Since(since).Round(silence), mark))
		}
		if time.Since(since) > patience {
			return elsewhere{why: fmt.Sprintf("has pushed nothing for %v and may wait for an answer, see %s", patience, j.URL), quiet: true}
		}
		if time.Since(asked) > patience/4 && time.Since(since) > patience/4 {
			if asked = time.Now(); l.empty() {
				if j.Asked.Once || !j.alone(l) {
					return elsewhere{why: "has nothing left, so its cloud session stands still", limit: true}
				}
				if rests++; rests <= 10 { // half hours, which are one window; the message that comes after it wakes the session
					since = asked
				}
			}
		}
	}
}

// came looks whether the last commit on the task's branch says that all is done. Then it brings the work home.
func (j *Job) came() (at string, done bool, err error) {
	branch := "refs/remotes/origin/" + j.Branch
	fetch(j.Repo, "work", look, work)
	if at, err = git(j.Repo, "rev-parse", "-q", "--verify", branch); err != nil {
		return "", false, nil // nothing yet
	}
	if m, _ := git(j.Repo, "log", "-1", "--format=%B", at); at != j.Base && strings.HasPrefix(m, mark) { // a task may begin where another ended
		when, _ := git(j.Repo, "log", "-1", "--format=%ct", at)
		sec, _ := strconv.ParseInt(when, 10, 64)
		j.ended = time.Unix(sec, 0) // this computer may have slept since then
		return at, true, j.home(at, m)
	}
	return at, false, nil
}

// home takes the answer out of the last commit from the cloud and gives the work a branch here.
func (j *Job) home(at, message string) error {
	answer, used := counted(message) // before the cut, as it may stand on either side
	answer, _, _ = strings.Cut(answer, "\n\nCo-Authored-By:")
	j.Spent = j.Spent.plus(used)
	j.Answer = strings.TrimSpace(strings.TrimPrefix(answer, mark))
	if _, err := git(j.Repo, "diff", "--quiet", at+"^", at); err == nil {
		at += "^" // it is empty, as it should be, so the branch goes without it
	}
	if _, err := git(j.Repo, "branch", "-f", j.Branch, at); err != nil {
		return fmt.Errorf("the work is on the remote in %s, but the branch here cannot follow: %w", j.Branch, err)
	}
	return nil
}

// empty asks whether an account has used up a window that has not ended yet.
func (l Login) empty() bool {
	l = l.latest(fresh)
	now := time.Now()
	return !l.Read.IsZero() && (l.Five < 1 && now.Before(l.FiveReset) || l.Week < 1 && now.Before(l.WeekReset))
}

// alone says that no other account could go on with the task, while this one gets room again in the coming hours.
func (j *Job) alone(l Login) bool {
	on, _ := running()
	ls, _ := j.fit(logins(fresh), nil, on)
	left := time.Until(l.latest(fresh).back(time.Now()))
	return len(ls) == 0 && left > 0 && left < 5*time.Hour
}

func (j *Job) tell(text string) error {
	if text == "" {
		return fmt.Errorf("which message?")
	}
	if j.away() && j.Order != "" {
		return j.send("tell", text)
	} else if j.Where == "here" {
		return j.post(text)
	}
	for _, l := range config().Logins {
		if l.ID == j.Login && j.URL != "" {
			s := string(l.within(time.Minute, "-p", text, "--cloud", filepath.Base(j.URL), "--output-format", "json")) // on a busy computer it takes half a minute
			if strings.Contains(s, `"ok":true`) {
				return nil
			}
			return fmt.Errorf("the message did not arrive: %s", cmp.Or(short(s), "Claude Code gave no answer"))
		}
	}
	return fmt.Errorf("its account is not one of Colony's any more, so nobody can write to it")
}

var codes = regexp.MustCompile("\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b[\\[(][0-9;?<>=]*[a-zA-Z]|[\x00-\x08\x0e-\x1f]")

func short(s string) string {
	s = strings.Join(strings.Fields(codes.ReplaceAllString(s, " ")), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500]) + "…"
	}
	return s
}
