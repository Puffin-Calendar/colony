package main

import (
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Lend is a project of another computer for which this one does tasks.
type Lend struct {
	Project string   `json:"project"` // plain, as that computer writes it in its orders
	Dir     string   `json:"dir"`     // the project here; all goes to and from its origin
	Keys    [][]byte `json:"keys"`    // only what one of these has signed is done
}

func lend(code string) error {
	u, _ := os.UserHomeDir()
	os.Setenv("PATH", filepath.Join(u, ".local", "bin")+":"+os.Getenv("PATH")) // where Claude Code's installer puts it
	if code == "off" {
		return lendNoMore()
	} else if code == "" {
		return serve()
	}
	l, err := join(code)
	if err != nil {
		return err
	}
	fmt.Printf("\nThis computer is %s. It does tasks for %s that your other computer has signed, each in a copy of its own.\n", config().Me, l.Project)
	lock := hold("lend.lock", syscall.LOCK_EX|syscall.LOCK_NB)
	if lock == nil {
		fmt.Println("It lends itself already, and now for this project too.")
		return nil
	}
	lock.Close()
	if yes("Start this by itself whenever this computer starts?", true) {
		if err = autostart(); err == nil {
			fmt.Println("It waits for tasks in the background now. `colony lend off` ends that.")
			return nil
		}
		fmt.Println(err)
	}
	return serve()
}

// join gets this computer ready for the project in a code: Claude Code, an account, the project, and a name of its own.
func join(code string) (l Lend, err error) {
	b, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || len(b) <= ed25519.PublicKeySize {
		return l, fmt.Errorf("this code is not whole: copy the full line that `colony computer` prints on the other computer")
	}
	key, at := b[:ed25519.PublicKeySize], string(b[ed25519.PublicKeySize:])
	if _, err := exec.LookPath("git"); err != nil {
		return l, fmt.Errorf("git is missing: install it, then run this line again")
	}
	if err := claude(); err != nil {
		return l, err
	}
	if len(config().Logins) == 0 && !known(terminal()) {
		fmt.Println("Sign in to Claude Code:")
		ls, err := add(nil)
		if err == nil {
			err = settings(func(c *Config) { c.Logins = ls })
		}
		if err != nil {
			return l, err
		}
	}
	l = Lend{Project: plain(at)}
	wd, _ := os.Getwd()
	if repo, err := project(wd); err == nil && plain(address(repo)) == l.Project {
		l.Dir = repo
	} else if l.Dir, err = clone(at); err != nil {
		return l, err
	}
	err = settings(func(c *Config) {
		if c.Me == "" {
			host, _ := os.Hostname()
			host, _, _ = strings.Cut(strings.ToLower(host), ".")
			c.Me = cmp.Or(strings.Join(word.FindAllString(host, -1), "-"), "computer") + "-" + strings.ToLower(rand.Text()[:4])
		}
		if i := slices.IndexFunc(c.Lends, func(x Lend) bool { return x.Project == l.Project }); i >= 0 {
			l.Keys = slices.DeleteFunc(c.Lends[i].Keys, func(k []byte) bool { return string(k) == string(key) })
			c.Lends = slices.Delete(c.Lends, i, i+1)
		}
		l.Keys = append(l.Keys, key)
		c.Lends = append(c.Lends, l)
	})
	if err != nil {
		return l, err
	}
	if err := l.beat(); err != nil {
		return l, fmt.Errorf("git can read the project here, but not push to it: %w", err)
	}
	return l, nil
}

// clone gets the project by the way that git can go here, which may be https where the other computer uses ssh.
func clone(at string) (string, error) {
	dir := home("projects", strings.ReplaceAll(strings.Trim(plain(at), "/"), "/", "-"))
	if there(dir) {
		return dir, nil
	}
	ways := []string{at}
	if host, path, _ := strings.Cut(plain(at), "/"); host != "" {
		ways = append(ways, "https://"+host+"/"+path+".git", "git@"+host+":"+path+".git")
	}
	u, _ := os.UserHomeDir()
	var why error
	for _, way := range ways {
		_, err := git(u, "ls-remote", way, "HEAD")
		if err == nil {
			return dir, attached(os.Environ(), u, "git", "clone", way, dir)
		}
		why = cmp.Or(why, err)
	}
	gh := func(args ...string) bool {
		return attached(os.Environ(), u, "gh", append([]string{"auth"}, args...)...) == nil
	}
	if _, err := exec.LookPath("gh"); err == nil && strings.HasPrefix(plain(at), "github.com/") &&
		yes("git cannot get at "+plain(at)+" here yet. Sign in to GitHub?", true) && gh("login", "-h", "github.com", "-p", "https") && gh("setup-git") {
		return clone(at)
	}
	return "", fmt.Errorf("git cannot get at %s here yet: %w\nLet it in first, for GitHub with `gh auth login`, then run this line again", plain(at), why)
}

var (
	names      = regexp.MustCompile(`^[a-z0-9-]+$`)
	notOurs    = errors.New("it is not for us")
	doneBefore = errors.New("it was done before")
)

// open reads an order and refuses whatever this computer must not do. seen holds the number of the last order that was
// done for each task, for ever, so that nobody can bring back an old one.
func (l Lend) open(raw, ref, me string, seen map[string]int64) (o order, err error) {
	_, message, _ := strings.Cut(raw, "\n\n")
	p := strings.Split(message, "\n\n")
	if p[0] != ordered || len(p) != 3 {
		return o, notOurs
	}
	sig, _ := base64.StdEncoding.DecodeString(p[2])
	if !slices.ContainsFunc(l.Keys, func(k []byte) bool { return ed25519.Verify(k, []byte(p[1]), sig) }) {
		return o, fmt.Errorf("it is not signed by a computer for which this one works")
	}
	if err := json.Unmarshal([]byte(p[1]), &o); err != nil {
		return o, err
	}
	switch {
	case o.Project != l.Project:
		return o, fmt.Errorf("it is for another project")
	case o.For != me:
		return o, notOurs
	case o.ref() != ref || !names.MatchString(o.ID):
		return o, fmt.Errorf("it lies in a wrong place")
	case o.N <= seen[o.ID]:
		return o, doneBefore
	case o.Do != "drop" && time.Since(time.UnixMilli(o.N)) > 24*time.Hour:
		return o, fmt.Errorf("it is more than a day old")
	}
	return o, nil
}

// lent holds the tasks of others that are at work on this computer.
var lent sync.Map

type held struct {
	dir, order string
	halt       atomic.Bool // nobody waits for it any more
}

func halted(id string) bool {
	h, ok := lent.Load(id)
	return ok && h.(*held).halt.Load()
}

// near and far are how often serve looks for orders: while there is work, and when it has been quiet for a while.
var near, far = 10 * time.Second, time.Minute

// serve does tasks for other computers until somebody ends it. It uses no AI, so waiting costs nothing.
func serve() error {
	lock := hold("lend.lock", syscall.LOCK_EX|syscall.LOCK_NB)
	if lock == nil {
		return fmt.Errorf("this computer lends itself already")
	}
	defer lock.Close()
	c := config()
	if len(c.Lends) == 0 {
		return fmt.Errorf("this computer does not know for whom yet: `colony computer` on the other one prints the line to paste here")
	}
	for _, l := range c.Lends {
		git(l.Dir, "maintenance", "run", "--auto", "--quiet") // nobody else tidies up this copy, and one at a time is safe
		fmt.Printf("%s waits for tasks for %s. Ctrl-C ends it.\n", c.Me, l.Project)
		for _, j := range jobs() {
			if j.lent() && j.Repo == l.Dir {
				l.work(&j) // it was at work when this ended
			}
		}
	}
	refused, trouble, last := map[string]bool{}, "", time.Now()
	for ; len(c.Lends) > 0; c = config() {
		now := ""
		for _, l := range c.Lends {
			work, err := l.look(refused)
			if work {
				last = time.Now()
			}
			if err = cmp.Or(err, l.beat()); err != nil {
				l.unlock()
				now += l.Project + ": " + err.Error() + ". It goes on trying.\n"
			}
		}
		if now != trouble {
			trouble = now
			fmt.Print(now)
		}
		if time.Since(last) < 15*far {
			time.Sleep(near)
		} else {
			time.Sleep(far)
		}
	}
	return nil // somebody has turned it off
}

// stale is the age at which a lock on one of Colony's refs belongs to nobody any more: git holds one for a moment.
var stale = time.Minute

// unlock removes such locks. A git that was killed, or lost its power, leaves them, and no later one gets past them.
func (l Lend) unlock() {
	filepath.WalkDir(filepath.Join(l.Dir, ".git", "refs", "colony"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".lock") {
			return nil
		}
		if i, err := d.Info(); err == nil && time.Since(i.ModTime()) > stale {
			os.Remove(p)
		}
		return nil
	})
}

// look does what new orders say, and ends a task whose order has gone. It is true while there is work.
func (l Lend) look(refused map[string]bool) (work bool, err error) {
	if _, err := git(l.Dir, "fetch", "-q", "--prune", "--no-tags", "--no-write-fetch-head", "origin", "+"+tasks+"*:"+tasks+"*"); err != nil {
		return false, err
	}
	list, err := git(l.Dir, "for-each-ref", "--format=%(objectname) %(refname)", tasks) // the orders for a task in their turn
	if err != nil {
		return false, err
	}
	lent.Range(func(id, h any) bool {
		if h := h.(*held); h.dir == l.Dir && !strings.Contains(list, h.order) {
			h.halt.Store(true)
			(&Job{ID: id.(string)}).end()
		}
		work = true
		return true
	})
	seen, me, full, waits := map[string]int64{}, config().Me, false, map[string]bool{}
	if err := load("seen.json", &seen); err != nil {
		return work, err // without it an old order could come back
	}
	for _, line := range strings.Split(list, "\n") {
		at, ref, _ := strings.Cut(line, " ")
		raw, err := git(l.Dir, "cat-file", "commit", at)
		if err != nil || refused[at] {
			continue
		}
		o, err := l.open(raw, ref, me, seen)
		if err != nil {
			if refused[at] = true; err != notOurs {
				fmt.Printf("Refused %s: %v\n", strings.TrimPrefix(ref, tasks), err)
			}
			if err == doneBefore {
				push(l.Dir, "origin", ":"+ref)
			}
			continue
		}
		work = true
		_, busy := lent.Load(o.ID)
		_, hears := workers.Load(o.ID)
		if waits[o.ID] || busy && !(hears && o.Do == "tell") || o.Do == "run" && (full || !room()) {
			waits[o.ID] = true // and so does what comes after it
			continue
		}
		before := seen[o.ID]
		seen[o.ID] = o.N
		if err := save("seen.json", seen); err != nil {
			return true, err // what it cannot remember it must not do
		}
		j, err := find(o.ID)
		switch {
		case o.Do == "run":
			if full = l.take(ref, at); full { // the next one when this one counts as running
				l.start(j, o)
			} else {
				seen[o.ID] = before
				save("seen.json", seen)
			}
			continue
		case err == nil && o.Do == "tell":
			if err := j.hear(o.Text); err != nil {
				fmt.Printf("%s: a message came too late: %v\n", o.ID, err)
			}
		case err == nil && o.Do == "drop":
			if err := j.drop(); err != nil {
				fmt.Println(err)
			} else {
				j.forget()
				push(l.Dir, "origin", ":refs/heads/"+j.Branch)
			}
		}
		push(l.Dir, "origin", ":"+ref)
	}
	return work, nil
}

// room says whether this computer can do one more task now.
func room() bool {
	on, at := running()
	free := func(l Login) bool { return on[l.ID] < config().Most }
	return at["here"] < slots && slices.ContainsFunc(rank(logins(10*time.Minute), on, time.Now(), keep), free)
}

// take puts our own commit in the place of an order. The other computer may take the order back at the same moment, and
// only one of the two pushes gets through.
func (l Lend) take(ref, at string) bool {
	c, err := note(l.Dir, taken+"\n\n"+rand.Text(), noFiles(l.Dir), at)
	if err != nil {
		return false
	}
	err = push(l.Dir, "--force-with-lease="+ref+":"+at, "origin", c+":"+ref)
	for ; err != nil; time.Sleep(near) { // it may have got there all the same, so we have to know
		var now string
		if now, err = git(l.Dir, "ls-remote", "origin", ref); err == nil && !strings.HasPrefix(now, c) {
			return false
		}
	}
	git(l.Dir, "update-ref", ref, c)
	return true
}

// start does the task of an order: a new one, or one that ended early here and goes on from its branch.
func (l Lend) start(j *Job, o order) {
	if j == nil {
		j = &Job{ID: o.ID, Task: o.Text, Repo: l.Dir, Branch: "colony/" + o.ID, Base: o.Base, Where: "here", Started: time.Now()}
	}
	if a, err := account(accounts(), o.Login); err == nil {
		o.Login = a.ID
	}
	j.Asked, j.Order = options{Login: o.Login, Model: o.Model, Once: o.Once}, o.ref()
	j.save()
	if _, err := git(l.Dir, "config", "user.email"); err != nil { // git here does not know the person yet
		git(l.Dir, "config", "user.name", o.Name)
		git(l.Dir, "config", "user.email", o.Email)
	}
	l.work(j)
}

// work does a task beside the others and tells the computer that gave it.
func (l Lend) work(j *Job) {
	lent.Store(j.ID, &held{dir: l.Dir, order: j.Order})
	go func() {
		defer lent.Delete(j.ID)
		var err error
		if j.State != "done" {
			if err = j.do(os.Stdout); err != nil {
				fmt.Printf("%s: %v\n", j.ID, err)
				j.back()
			}
		}
		for l.report(j, err) != nil {
			time.Sleep(far)
		}
	}()
}

// report brings the work to its branch on the remote, and there the answer, or else the reason why it ended early.
func (l Lend) report(j *Job, failed error) error {
	tip, err := git(l.Dir, "rev-parse", "-q", "--verify", "refs/heads/"+j.Branch)
	if err != nil {
		tip = j.Base // it has changed nothing
	}
	if failed == nil {
		if tip, err = note(l.Dir, mark+"\n\n"+j.Answer, tip+"^{tree}", tip); err != nil {
			return err
		}
	}
	if tip != j.Base {
		if err := push(l.Dir, "origin", "+"+tip+":refs/heads/"+j.Branch); err != nil {
			return err
		}
	}
	at, gone := git(l.Dir, "rev-parse", "-q", "--verify", j.Order)
	if gone == nil && failed == nil {
		push(l.Dir, "origin", ":"+j.Order)
	} else if gone == nil && !halted(j.ID) {
		why, err := note(l.Dir, halt+"\n\n"+failed.Error(), noFiles(l.Dir))
		if err == nil {
			err = push(l.Dir, "--force-with-lease="+j.Order+":"+at, "origin", why+":"+j.Order)
		}
		if err != nil {
			return err
		}
	}
	if j.Order = ""; failed == nil && j.drop() == nil {
		j.forget()
	} else {
		j.save()
	}
	return nil
}

var beats = map[string]Computer{}

// beat tells the other computers that this one is there, at once when something changed and otherwise now and then.
func (l Lend) beat() error {
	_, at := running()
	now := Computer{Says: fmt.Sprintf("%d running, room for %d", at["here"], max(0, slots-at["here"])), Heard: time.Now()}
	if last := beats[l.Dir]; last.Says == now.Says && time.Since(last.Heard) < beat {
		return nil
	}
	c, err := note(l.Dir, now.Says, noFiles(l.Dir))
	if err == nil {
		err = push(l.Dir, "origin", "+"+c+":"+helpers+config().Me)
	}
	if err == nil {
		beats[l.Dir] = now
	}
	return err
}
