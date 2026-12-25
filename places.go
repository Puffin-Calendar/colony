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
	if p.At == "" {
		return exec.CommandContext(ctx, "sh", "-c", line)
	}
	return exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=4", "-o", "ServerAliveInterval=15", p.At, path+line)
}

func (p Place) sh(line string) (string, error) {
	out, err := p.command(context.Background(), line).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("%s", short(s+" "+err.Error()))
	}
	return s, nil
}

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
		wait.Add(1)
		go func() {
			defer wait.Done()
			b, ok := p.busy()
			if load[i] = b + float64(running[p.Name])/4; !ok {
				load[i] = 1e9
			}
		}()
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
func slots() int { return max(2, runtime.NumCPU()/4) }

func (p Place) tree(j *Job) string { return filepath.Join(p.Root, "work", j.ID, "tree") }
func (p Place) temp(j *Job) string { return filepath.Join(p.Root, "work", j.ID, "tmp") }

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
	if _, err := p.sh("mkdir -p " + quote(p.temp(j))); err != nil {
		return err
	}
	if p.At == "" {
		if _, err := git(repo, "worktree", "add", "-q", "-b", j.Branch, p.tree(j), j.Base); err != nil {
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
	if _, err := git(j.Repo, "push", "-q", p.At+":"+repo, j.Base+":refs/heads/"+j.Branch); err != nil {
		return err
	}
	_, err := p.git(repo, "worktree", "add", "-q", p.tree(j), j.Branch)
	return err
}

// back brings the branch home and removes the copy.
func (p Place) back(j *Job) error {
	tree, repo := p.tree(j), p.repo(j)
	if s, _ := p.git(tree, "status", "--porcelain"); s != "" {
		p.git(tree, "add", "-A")
		if _, err := p.git(tree, "commit", "-q", "-m", title(j.Task)); err != nil {
			return fmt.Errorf("not all is committed, the rest lies in %s (%s): %v", tree, p.Name, err)
		}
	}
	if p.At != "" {
		if _, err := git(j.Repo, "fetch", "-q", p.At+":"+repo, "+refs/heads/"+j.Branch+":refs/heads/"+j.Branch); err != nil {
			return fmt.Errorf("the work is done but still on %s, in %s: %v", p.Name, repo, err)
		}
	}
	if _, err := p.git(repo, "worktree", "remove", tree); err != nil {
		return nil // git keeps a copy that still holds something
	}
	if p.At != "" {
		p.git(repo, "branch", "-D", j.Branch)
	}
	p.sh("rm -rf " + quote(filepath.Dir(tree)))
	return nil
}

// packages gives a copy the installed packages that git does not carry. On a Mac this takes no space and almost no time.
func packages(repo, tree string) {
	how := "-R --reflink=auto"
	if runtime.GOOS == "darwin" {
		how = "-cR"
	}
	for _, d := range []string{"node_modules", ".venv"} {
		if _, err := git(repo, "check-ignore", "-q", d); err == nil {
			here().sh("cp " + how + " " + quote(filepath.Join(repo, d), filepath.Join(tree, d)))
		}
	}
}
