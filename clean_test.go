package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	repo, _ := world(t, "a")
	fast(t)
	do := func(line string) {
		t.Helper()
		c := exec.Command("sh", "-ec", line)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(line, string(out))
		}
	}
	cleaned := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := clean(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	here, _ := must(t, "Add a line", options{On: "here"})
	cloud, _ := must(t, "Add a line", options{On: "cloud"})
	nothing, _ := must(t, "Look. Change no file.", options{On: "here"})
	(&Job{ID: "stopped", State: "stopped", Where: "here", Repo: repo}).save()
	(&Job{ID: "other", State: "done", Where: "here", Repo: "/other"}).save()

	s := cleaned()
	for _, want := range []string{"kept     " + here.ID, "kept     " + cloud.ID, "removed  " + nothing.ID, "kept     stopped"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if show(t, here, "who.txt") == "" || show(t, cloud, "cloud.txt") == "" || onGitHub(cloud) == "" {
		t.Fatal("work that nobody merged is gone")
	}

	// A branch that was deleted on the remote holds nothing any more, though we still know it.
	do("git push -q --no-verify origin " + here.Branch + ":refs/heads/feature && git fetch -q origin && git push -q --no-verify origin :feature")
	do("git update-ref refs/remotes/origin/feature " + here.Branch)
	if s := cleaned(); !strings.Contains(s, "kept     "+here.ID) {
		t.Error("its work was only on a branch that the remote no longer has:", s)
	}

	do("git merge -q --no-edit " + here.Branch)
	do("git push -q --no-verify origin " + cloud.Branch + ":refs/heads/dev") // merged on the remote, and not here
	if s := cleaned(); !strings.Contains(s, "removed  "+here.ID) || !strings.Contains(s, "removed  "+cloud.ID) {
		t.Error("merged work is safe, so its task can go:", s)
	}
	if b, _ := git(repo, "branch", "--list", "colony/*"); b != "" || onGitHub(cloud) != "" {
		t.Error("a branch stayed:", b, onGitHub(cloud))
	}
	if _, err := find("other"); err != nil {
		t.Error("a task of another project is gone")
	}
}

// Somebody may go on with a task's branch on the remote after its first part was merged.
func TestCleanKeepsLateWork(t *testing.T) {
	repo, _ := world(t, "a")
	fast(t)
	j, _ := must(t, "Add a line", options{On: "cloud"})
	c := exec.Command("sh", "-ec", `git merge -q --no-edit `+j.Branch+` && git checkout -q --detach origin/`+j.Branch+` && echo x > late.txt &&
		git add . && git commit -qnm late && git push -q --no-verify origin HEAD:`+j.Branch+` && git checkout -q main`)
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	var out bytes.Buffer
	if err := clean(&out); err != nil || !strings.Contains(out.String(), "kept     "+j.ID) || onGitHub(j) == "" {
		t.Error("the late work is gone:", err, out.String())
	}
}

func TestOpenCleans(t *testing.T) {
	repo, _ := world(t, "a")
	merged, _ := must(t, "Add a line", options{On: "here"})
	if _, err := git(repo, "merge", "-q", merged.Branch); err != nil {
		t.Fatal(err)
	}
	open, _ := must(t, "Add a line", options{On: "here"})
	says(t)
	until(t, "the merged task goes by itself", func() bool { _, err := find(merged.ID); return err != nil })
	turn("clean.lock")() // now it has looked at all tasks
	if _, err := find(open.ID); err != nil || show(t, open, "who.txt") == "" {
		t.Error("work that nobody merged is gone:", err)
	}
}
