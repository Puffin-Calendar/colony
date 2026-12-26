package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func quote(args ...string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// feed runs a line of shell with this input and returns what it prints. Warnings only count when it fails.
func feed(input, line string) (string, error) {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
	defer stop()
	c := exec.CommandContext(ctx, "sh", "-c", line)
	c.WaitDelay = 5 * time.Second // what the command started may outlive it and keep its output open
	c.Stdin = strings.NewReader(input)
	out, err := c.Output()
	s := strings.TrimSpace(string(out))
	if e, ok := err.(*exec.ExitError); ok {
		err = fmt.Errorf("%s", short(s+" "+string(e.Stderr)+" "+err.Error()))
	}
	return s, err
}

func sh(line string) (string, error) { return feed("", line) }

// No git that comes from us, also not that of a task, tidies up the repository by itself. Git 2.54 lets several of these
// run at once in the background, and they delete each other's packs with the work in them. The person's own git goes on
// tidying up.
func init() {
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT")) // the person may have settings there too
	os.Setenv(fmt.Sprint("GIT_CONFIG_KEY_", n), "maintenance.auto")
	os.Setenv(fmt.Sprint("GIT_CONFIG_VALUE_", n), "false")
	os.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(n+1))
}

func git(dir string, args ...string) (string, error) {
	return sh("GIT_TERMINAL_PROMPT=0 git -C " + quote(append([]string{dir}, args...)...))
}

// push takes turns: when several tasks start from work that the remote does not have yet, only the first one uploads it.
func push(repo string, args ...string) error {
	if l := hold("git.lock", syscall.LOCK_EX); l != nil {
		defer l.Close()
	}
	_, err := git(repo, append([]string{"-c", "http.postBuffer=200000000", "push", "-q", "--no-verify"}, args...)...)
	return err
}

// fetch gets refs, unless a fetch that began at most `old` before we asked has got them: the tasks of a project look every
// few seconds, and one fetch is enough for all. FETCH_HEAD stays as it is, as a `git pull` of the person may be about to
// read it.
func fetch(repo, what string, old time.Duration, refs ...string) (err error) {
	since := time.Now().Add(-old)
	if l := hold("fetch-"+what+strings.ReplaceAll(repo, "/", "-"), syscall.LOCK_EX); l != nil {
		defer l.Close()
		began := time.Now()
		last, _ := io.ReadAll(l) // a dot, and what went wrong
		if s, err := l.Stat(); err == nil && len(last) > 0 && s.ModTime().After(since) {
			if len(last) > 1 {
				return errors.New(string(last[1:]))
			}
			return nil
		}
		defer func() {
			said := "."
			if err != nil {
				said += err.Error()
			}
			l.Truncate(0)
			l.WriteAt([]byte(said), 0)
			os.Chtimes(l.Name(), began, began)
		}()
	}
	_, err = git(repo, append([]string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", "origin"}, refs...)...)
	return err
}

// project is the main folder of a project, also when we stand in one of its worktrees.
func project(dir string) (string, error) {
	s, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return strings.TrimSuffix(s, "/.git"), err
}

// slots is how many tasks run on this computer at once: their tests are what makes it slow.
var slots = max(2, runtime.NumCPU()/4)

func (j *Job) dir(name string) string { return home("work", j.ID, name) }
func (j *Job) tree() string           { return j.dir("tree") }

func there(file string) bool { _, err := os.Lstat(file); return !os.IsNotExist(err) }

// copy makes the private copy of the project in which a task works, on a branch of its own. It says whether that branch
// was there already, so that it may hold work.
func (j *Job) copy() (begun bool, err error) {
	if l := hold("git.lock", syscall.LOCK_EX); l != nil { // git does not like two at once in the same repository
		defer l.Close()
	}
	if _, err := git(j.Repo, "rev-parse", "-q", "--verify", "refs/heads/"+j.Branch); err == nil {
		begun = true
	} else if _, err := git(j.Repo, "branch", j.Branch, j.Base); err != nil {
		return false, err
	}
	if _, err := git(j.Repo, "worktree", "add", "-q", j.tree(), j.Branch); err != nil {
		return begun, err
	}
	packages(j.Repo, j.tree())
	return begun, nil
}

// stand makes the place from which a cloud session starts. The session begins on the commit of the branch that is
// checked out there, with the rules, hooks and skills of that commit. The place has no files: the cloud gets them from
// GitHub.
func (j *Job) stand(branch, from string) error {
	j.leave(branch)
	if l := hold("git.lock", syscall.LOCK_EX); l != nil {
		defer l.Close()
	}
	_, err := git(j.Repo, "worktree", "add", "-q", "--no-checkout", "--no-track", "-B", branch, j.tree(), from)
	return err
}

// leave removes that place again.
func (j *Job) leave(branch string) {
	if l := hold("git.lock", syscall.LOCK_EX); l != nil {
		defer l.Close()
	}
	if there(j.tree()) {
		git(j.Repo, "worktree", "remove", "--force", j.tree())
		git(j.Repo, "branch", "-D", branch)
	}
	os.RemoveAll(home("work", j.ID))
}

// end stops the Claude Code that works on a task, with all it started. Its process id lies beside the copy, so this also
// works when the colony that started it is gone.
func (j *Job) end() {
	pid := quote(j.dir("pid"))
	sh("n=$(cat " + pid + " 2>/dev/null) && ps -o command= -p $n | grep -q claude && { kill -- -$n || kill $n; } 2>/dev/null && " +
		"for i in 1 2 3 4 5 6 7 8 9 10; do kill -0 $n 2>/dev/null || break; sleep 0.5; done; rm -f " + pid)
}

// back puts all that the task has written on its branch, whether it committed it or not, and then removes the copy. When
// anything is in doubt the copy stays, and the error says where it is.
func (j *Job) back() error {
	tree := j.tree()
	stays := func(err error) error { return fmt.Errorf("its copy stays in %s: %w", tree, err) }
	changed, err := git(tree, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return stays(err)
	}
	if changed != "" {
		if _, err := git(tree, "add", "-A"); err != nil {
			return stays(err)
		}
		if _, err := git(tree, "commit", "-q", "--no-verify", "-m", title(j.Task)); err != nil {
			return stays(err)
		}
	}
	// A task may have left its branch for another one, or for none. Its branch follows when that loses nothing.
	within := func(a, b string) bool { _, err := git(tree, "merge-base", "--is-ancestor", a, b); return err == nil }
	if !within("HEAD", j.Branch) {
		if !within(j.Branch, "HEAD") {
			return stays(fmt.Errorf("it left the branch %s and changed both", j.Branch))
		}
		if _, err := git(tree, "checkout", "-q", "-B", j.Branch); err != nil {
			return stays(err)
		}
	}
	return j.clean()
}

// clean removes the copy, unless it holds something that is not committed.
func (j *Job) clean() error {
	j.end()
	if l := hold("git.lock", syscall.LOCK_EX); l != nil { // while one goes, git can fail to make another
		defer l.Close()
	}
	if there(j.tree()) {
		if _, err := git(j.Repo, "worktree", "remove", j.tree()); err != nil {
			return fmt.Errorf("its copy stays in %s: %w", j.tree(), err)
		}
	}
	return os.RemoveAll(home("work", j.ID))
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
			sh("cp " + how + " " + quote(filepath.Join(repo, d), filepath.Join(tree, d)))
		}
	}
}
