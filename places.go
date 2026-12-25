package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Place is a computer that can do a task: this one, or another that ssh reaches. The cloud is not a Place: Claude Code
// itself starts its sessions there.
type Place struct {
	Name string `json:"name"`
	At   string `json:"at"`   // for ssh, such as me@studio.local; empty for this computer
	Root string `json:"root"` // Colony's folder there
}

func here() Place { return Place{Name: "here", Root: home()} }

// path helps on other computers, where the shell of ssh finds fewer programs than a terminal does.
const path = `PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; `

func quote(args ...string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// command prepares a line of shell on this place.
func (p Place) command(ctx context.Context, line string) *exec.Cmd {
	c := exec.CommandContext(ctx, "sh", "-c", line)
	if p.At != "" {
		c = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=4", "-o", "ServerAliveInterval=15", p.At, path+line)
	}
	c.WaitDelay = 5 * time.Second // what the command started may outlive it and keep its output open
	return c
}

// feed runs a line of shell with this input and returns what it prints. Warnings only count when it fails.
func (p Place) feed(input, line string) (string, error) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
	defer stop()
	c := p.command(ctx, line)
	c.Stdin = strings.NewReader(input)
	out, err := c.Output()
	s := strings.TrimSpace(string(out))
	if e, ok := err.(*exec.ExitError); ok {
		err = fmt.Errorf("%s", short(s+" "+string(e.Stderr)+" "+err.Error()))
	}
	return s, err
}

func (p Place) sh(line string) (string, error) { return p.feed("", line) }

func (p Place) git(dir string, args ...string) (string, error) {
	return p.sh("GIT_TERMINAL_PROMPT=0 git -C " + quote(append([]string{dir}, args...)...))
}

func git(dir string, args ...string) (string, error) { return here().git(dir, args...) }

var loads = regexp.MustCompile(`^(\d+) .*load averages?: *([\d.,]+?),? `)

// busy is the load for each core. A computer that does not answer in time is not ok.
func (p Place) busy() (float64, bool) {
	ctx, stop := context.WithTimeout(context.Background(), 6*time.Second)
	defer stop()
	out, _ := p.command(ctx, "echo $(getconf _NPROCESSORS_ONLN) $(uptime)").Output()
	m := loads.FindStringSubmatch(string(out))
	if m == nil {
		return 0, false
	}
	cores, _ := strconv.ParseFloat(m[1], 64)
	load, _ := strconv.ParseFloat(strings.ReplaceAll(m[2], ",", "."), 64)
	return load / cores, true
}

// freest is the least busy of the person's computers; a task that runs there counts like four busy cores of sixteen.
func freest(others []Place, running map[string]int) Place {
	if len(others) == 0 {
		return here()
	}
	all := append([]Place{here()}, others...)
	load := make([]float64, len(all))
	var wait sync.WaitGroup
	for i, p := range all {
		wait.Go(func() {
			b, ok := p.busy()
			if load[i] = b + float64(running[p.Name])/4; !ok {
				load[i] = 1e9
			}
		})
	}
	wait.Wait()
	best := 0
	for i := range all {
		if load[i] < load[best] {
			best = i
		}
	}
	return all[best]
}

// slots is how many tasks run on this computer at once: their tests are what makes it slow.
var slots = max(2, runtime.NumCPU()/4)

func (p Place) work(j *Job, name string) string { return filepath.Join(p.Root, "work", j.ID, name) }
func (p Place) tree(j *Job) string              { return p.work(j, "tree") }

// repo is where git keeps the project on that place: here the project itself, elsewhere a bare repository that Colony
// fills over ssh, so the other computer needs no access to GitHub.
func (p Place) repo(j *Job) string {
	if p.At == "" {
		return j.Repo
	}
	return filepath.Join(p.Root, "repos", fmt.Sprintf("%s-%.4x.git", filepath.Base(j.Repo), sha256.Sum256([]byte(j.Repo))))
}

// copy makes the private copy of the project in which a task works, on a branch of its own.
func (p Place) copy(j *Job) error {
	repo := p.repo(j)
	if l := hold("copy.lock", syscall.LOCK_EX); l != nil { // git does not like two at once in the same repository
		defer l.Close()
	}
	if p.At == "" {
		git(repo, "branch", j.Branch, j.Base) // when it is there already, it may hold work
		if _, err := git(repo, "worktree", "add", "-q", p.tree(j), j.Branch); err != nil {
			return err
		}
		packages(repo, p.tree(j))
		return nil
	}
	if _, err := p.sh("git init -q --bare " + quote(repo)); err != nil {
		return err
	}
	for _, k := range []string{"user.name", "user.email"} {
		v, _ := git(j.Repo, "config", k)
		p.git(repo, "config", k, v)
	}
	if _, err := git(j.Repo, "push", "-q", "--no-verify", p.At+":"+repo, j.Base+":refs/heads/"+j.Branch); err != nil {
		return err
	}
	_, err := p.git(repo, "worktree", "add", "-q", p.tree(j), j.Branch)
	return err
}

// end stops the Claude Code that works on a task, with all it started. Its process id lies beside the copy, so this also
// works when the colony that started it, or the line to its computer, is gone.
func (p Place) end(j *Job) {
	pid := quote(p.work(j, "pid"))
	p.sh("n=$(cat " + pid + " 2>/dev/null) && ps -o command= -p $n | grep -q claude && { kill -- -$n || kill $n; } 2>/dev/null && " +
		"for i in 1 2 3 4 5 6 7 8 9 10; do kill -0 $n 2>/dev/null || break; sleep 0.5; done; rm -f " + pid)
}

// back brings home all that the task has written, whether it committed it or not, and then removes the copy. When
// anything is in doubt the copy stays, and the error says where it is.
func (p Place) back(j *Job) error {
	tree := p.tree(j)
	stays := func(err error) error { return fmt.Errorf("its copy stays in %s (%s): %w", tree, p.Name, err) }
	changed, err := p.git(tree, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return stays(err)
	}
	if changed != "" {
		if _, err := p.git(tree, "add", "-A"); err != nil {
			return stays(err)
		}
		if _, err := p.git(tree, "commit", "-q", "--no-verify", "-m", title(j.Task)); err != nil {
			return stays(err)
		}
	}
	// A task may have left its branch for another one, or for none. Its branch follows when that loses nothing.
	within := func(a, b string) bool { _, err := p.git(tree, "merge-base", "--is-ancestor", a, b); return err == nil }
	if !within("HEAD", j.Branch) {
		if !within(j.Branch, "HEAD") {
			return stays(fmt.Errorf("it left the branch %s and changed both", j.Branch))
		}
		if _, err := p.git(tree, "checkout", "-q", "-B", j.Branch); err != nil {
			return stays(err)
		}
	}
	if p.At != "" {
		if _, err := git(j.Repo, "fetch", "-q", p.At+":"+p.repo(j), "+refs/heads/"+j.Branch+":refs/heads/"+j.Branch); err != nil {
			return stays(err)
		}
	}
	return p.clean(j)
}

// clean removes the copy, unless it holds something that is not committed.
func (p Place) clean(j *Job) error {
	p.end(j)
	tree := quote(p.tree(j))
	if _, err := p.sh("test ! -e " + tree + " || git -C " + quote(p.repo(j)) + " worktree remove " + tree); err != nil {
		return fmt.Errorf("its copy stays in %s (%s): %w", p.tree(j), p.Name, err)
	}
	if p.At != "" {
		p.git(p.repo(j), "branch", "-D", j.Branch)
	}
	_, err := p.sh("rm -rf " + quote(filepath.Dir(p.tree(j))))
	return err
}

// packages gives a copy the installed node packages, which git does not carry. On a Mac this takes no space and almost
// no time. A Python environment is not copied: it points to the code of the project it was made for.
func packages(repo, tree string) {
	how := "-R --reflink=auto"
	if runtime.GOOS == "darwin" {
		how = "-cR"
	}
	ignored, _ := git(repo, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	for _, d := range strings.Split(ignored, "\n") {
		if d = strings.TrimSuffix(d, "/"); filepath.Base(d) == "node_modules" {
			here().sh("cp " + how + " " + quote(filepath.Join(repo, d), filepath.Join(tree, d)))
		}
	}
}
