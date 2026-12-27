package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// clean drops the tasks of this project that are done and whose work git finds on another branch, here or on the remote.
// Of all others it only says why they stay.
func clean(out io.Writer) error {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return err
	}
	defer turn("clean.lock")() // each chat that opens does this in the background
	mine := slices.DeleteFunc(jobs(), func(j Job) bool { return j.Repo != repo })
	if len(mine) == 0 {
		fmt.Fprintln(out, "There are no tasks in this project.")
		return nil
	}
	heads := "" // the branches that the remote has now; ours of it may be older
	if address(repo) != "" && slices.ContainsFunc(mine, func(j Job) bool { return j.State == "done" }) {
		if err := fetch(repo, "heads", 0, "+refs/heads/*:refs/remotes/origin/*"); err != nil {
			return err
		}
		if heads, err = git(repo, "ls-remote", "--heads", "origin"); err != nil {
			return err
		}
	}
	for _, j := range mine {
		err := fmt.Errorf("it is %s", j.State)
		if j.State == "done" {
			if err = j.merged(heads); err == nil {
				err = j.drop()
			}
		}
		if err != nil {
			fmt.Fprintf(out, "kept     %s: %v\n", j.ID, err)
			continue
		}
		j.forget()
		fmt.Fprintf(out, "removed  %s\n", j.ID)
	}
	return nil
}

// merged is no error when each branch of the task, here and on the remote, is part of a branch that is not Colony's.
func (j *Job) merged(heads string) error {
	tips := map[string]string{}
	here, err := git(j.Repo, "for-each-ref", "--format=%(objectname)", "refs/heads/"+j.Branch)
	if err != nil {
		return err
	} else if here != "" {
		tips[here] = j.Branch
	}
	for _, line := range strings.Split(heads, "\n") {
		if at, ref, _ := strings.Cut(line, "\t"); strings.HasPrefix(ref, "refs/heads/colony/"+j.ID) {
			tips[at] = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	for at, branch := range tips {
		if m, _ := git(j.Repo, "log", "-1", "--format=%B", at); strings.HasPrefix(m, mark) {
			if _, err := git(j.Repo, "diff", "--quiet", at+"^", at); err == nil {
				at += "^" // the last commit only holds the answer and is never merged
			}
		}
		if ok, err := contained(j.Repo, at, heads); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("the work in %s is on no other branch; when nobody needs it: colony drop %s", branch, j.ID)
		}
	}
	return nil
}

// contained says whether a commit is part of a branch that is not Colony's.
func contained(repo, at, heads string) (bool, error) {
	list, err := git(repo, "for-each-ref", "--contains", at, "--format=%(objectname)%09%(refname)", "refs/heads", "refs/remotes/origin")
	for _, line := range strings.Split(list, "\n") {
		tip, ref, _ := strings.Cut(line, "\t")
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && !strings.HasPrefix(name, "colony/") {
			return true, nil
		}
		// What we know of the remote may be a branch that it no longer has.
		name, ok := strings.CutPrefix(ref, "refs/remotes/origin/")
		if ok && !strings.HasPrefix(name, "colony/") && strings.Contains("\n"+heads+"\n", "\n"+tip+"\trefs/heads/"+name+"\n") {
			return true, nil
		}
	}
	return false, err
}
