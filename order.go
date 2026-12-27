package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Other computers get their tasks through the project's remote. An order is a commit without files that is signed here
// and lies under a ref of its own. The other computer takes it by putting its own commit in that place, and of two
// pushes only one can win. When the ref is gone, nobody waits for the task any more and it ends. The work comes back on
// the task's branch, as from the cloud.
type order struct {
	Project string // plain, so that an order cannot move to another project
	For     string // the one computer that may do it
	ID      string
	N       int64  // when it was signed, in milliseconds; of the orders for a task each has a higher one than the last
	Do      string // run, tell or drop
	Text    string

	Base, Model, Login, Name, Email string `json:",omitempty"` // only to run
	Once                            bool   `json:",omitempty"`
}

const (
	tasks, helpers = "refs/colony/tasks/", "refs/colony/computers/"

	// the first words of what lies there
	ordered, taken, halt = "Colony-Order", "Colony-Taken", "Colony-Stopped"
)

func (o order) ref() string { return tasks + o.ID + "." + strconv.FormatInt(o.N, 10) }

func (o order) seal(k ed25519.PrivateKey) string {
	b, _ := json.Marshal(o)
	return ordered + "\n\n" + string(b) + "\n\n" + base64.StdEncoding.EncodeToString(ed25519.Sign(k, b))
}

// key is what this computer signs its orders with. It never leaves it.
func key() (k ed25519.PrivateKey) {
	locked(func() {
		if load("key.json", &k); len(k) != ed25519.PrivateKeySize {
			_, k, _ = ed25519.GenerateKey(nil)
			save("key.json", k)
		}
	})
	return k
}

// address is where the project's remote is, without a password that may stand in it.
func address(repo string) string {
	s, _ := git(repo, "config", "remote.origin.url")
	if u, err := url.Parse(s); err == nil && strings.HasPrefix(u.Scheme, "http") {
		u.User = nil
		return u.String()
	}
	return s
}

var sshHost = regexp.MustCompile(`^(?:[^/:]+@)?([^/:]+):/*`)

// plain is an address without what differs between ssh and https.
func plain(at string) string {
	if u, err := url.Parse(at); err == nil && u.Host != "" {
		at = u.Hostname() + u.Path
	}
	return strings.TrimSuffix(strings.TrimSuffix(sshHost.ReplaceAllString(at, "$1/"), "/"), ".git")
}

// note makes a commit that carries a message of Colony itself, so it bears nobody's name.
func note(repo, message, tree string, parents ...string) (string, error) {
	args := []string{"-C", repo, "-c", "user.name=Colony", "-c", "user.email=colony@localhost", "commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	return feed(message, "git "+quote(args...))
}

// noFiles is git's name for a folder with nothing in it.
func noFiles(repo string) string { s, _ := git(repo, "mktree"); return s }

const installer = "curl -fsSL https://raw.githubusercontent.com/Puffin-Calendar/colony/main/install.sh | sh"

// computer says how another computer joins. The code holds this computer's public key and the project's address.
func computer() error {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return fmt.Errorf("go to the folder of a project first: another computer joins for one project")
	}
	at := address(repo)
	if at == "" {
		return errNoRemote
	}
	code := base64.RawURLEncoding.EncodeToString(append(key().Public().(ed25519.PublicKey), at...))
	fmt.Printf("\nPaste this into a terminal on the other computer (on Windows: in WSL):\n\n    %s && ~/.local/bin/colony lend %s\n\n"+
		"It then does tasks for %s that this computer has signed, and no others. `colony where` shows it here.\n", installer, code, plain(at))
	return nil
}

var errNoRemote = errors.New("this project has no remote, and other computers get their tasks through it: put it on GitHub or another git server first")

type Computer struct {
	Name, Says string
	Heard      time.Time
}

// A computer that lends itself says so every now and then. When it is quiet for longer, it is off or has no network.
var beat, quiet = 10 * time.Minute, 25 * time.Minute

func (c Computer) awake() bool { return time.Since(c.Heard) < quiet }

// orders fetches what the computers of a project say to each other.
func orders(repo string, old time.Duration) error {
	return fetch(repo, "orders", old, "--prune", "+"+tasks+"*:"+tasks+"*", "+"+helpers+"*:"+helpers+"*")
}

// computers are those that do tasks for this project.
func computers(repo string) (all []Computer, err error) {
	if address(repo) == "" {
		return nil, errNoRemote
	}
	if err := orders(repo, 0); err != nil {
		return nil, err
	}
	list, err := git(repo, "for-each-ref", "--format=%(refname:lstrip=3) %(committerdate:unix) %(subject)", helpers)
	for _, line := range strings.Split(list, "\n") {
		if f := strings.SplitN(line, " ", 3); len(f) == 3 {
			at, _ := strconv.ParseInt(f[1], 10, 64)
			all = append(all, Computer{f[0], short(f[2]), time.Unix(at, 0)})
		}
	}
	return all, err
}

// send signs an order for the computer that has the task and puts it where that computer looks.
func (j *Job) send(do, text string) error {
	o := order{Project: plain(address(j.Repo)), For: j.Where, ID: j.ID, N: time.Now().UnixMilli(), Do: do, Text: text}
	var from []string
	if do == "run" {
		o.Base, o.Model, o.Login, o.Once = j.Base, j.model(), j.Asked.Login, j.Asked.Once
		o.Name, _ = git(j.Repo, "config", "user.name")
		o.Email, _ = git(j.Repo, "config", "user.email")
		from = []string{j.Base} // so the push brings along what the task starts from
	}
	c, err := note(j.Repo, o.seal(key()), noFiles(j.Repo), from...)
	if err == nil {
		err = push(j.Repo, "origin", c+":"+o.ref())
	}
	if err != nil {
		return fmt.Errorf("the order did not get to the remote: %w", err)
	}
	if do == "run" {
		j.Order = o.ref()
		j.save()
	}
	return nil
}

// follow gives the task to another computer, unless it has it already, and waits until that computer has ended it.
func (j *Job) follow(out io.Writer) error {
	signs, since, gone, hint := "", time.Now(), 0, time.Now().Add(time.Minute)
	for ; ; time.Sleep(look) {
		orders(j.Repo, look)
		at, done, err := j.came()
		if done {
			j.over()
			return err
		} else if j.Order == "" {
			if err := j.send("run", j.Task); err != nil {
				return err
			}
			continue
		}
		news, _ := git(j.Repo, "log", "-1", "--format=%B", j.Order, "--")
		life, _ := git(j.Repo, "rev-parse", "-q", "--verify", helpers+j.Where)
		if now := at + news + life; now != signs {
			signs, since = now, time.Now()
		}
		switch word, why, _ := strings.Cut(news, "\n"); {
		case word == halt:
			j.over()
			return fmt.Errorf("%s: %s", j.Where, short(why))
		case word == taken && j.State != "running":
			if j.State = "running"; j.Began.IsZero() {
				j.Began = time.Now()
			}
			j.save()
			fmt.Fprintf(out, "%s runs (%s)\n", j.ID, j.place())
		case word == ordered && time.Now().After(hint):
			hint = hint.AddDate(1, 0, 0) // once is enough
			fmt.Fprintf(out, "%s waits: %s takes it when it has room and `colony lend` runs there\n", j.ID, j.Where)
		case word == "":
			if gone++; gone > 3 {
				j.over()
				return fmt.Errorf("its order has gone from the remote without an answer; `colony again %s` sends it again", j.ID)
			}
		}
		if time.Since(since) > quiet {
			return fmt.Errorf("%s has not been heard of for %v. What the task has written is safe there; `colony again %s` waits on", j.Where, quiet, j.ID)
		}
	}
}

// over removes the order to do the task. A computer that is still at work on it then ends it and keeps what is there.
func (j *Job) over() error {
	if j.Order == "" {
		return nil
	}
	if err := push(j.Repo, "origin", ":"+j.Order); err != nil {
		if left, e := git(j.Repo, "ls-remote", "origin", j.Order); e != nil || left != "" {
			return err
		}
	}
	git(j.Repo, "update-ref", "-d", j.Order)
	j.Order = ""
	j.save()
	return nil
}
