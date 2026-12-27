package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestStats(t *testing.T) {
	repo, dir := world(t, "a", "b")
	show := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := stats(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := show(); !strings.Contains(s, "No task") {
		t.Error(s)
	}
	j, _ := must(t, "Add a line", options{On: "here"})
	if j.drop() != nil {
		t.Fatal("the task should go")
	}
	j.forget()
	if s := show(); !strings.Contains(s, "$0.25") || !strings.Contains(s, "2.0k") || !strings.Contains(s, "Add a line") {
		t.Error("the history should outlive the task:", s)
	}
	must(t, "Check. Change no file.", options{On: "here", Once: true})
	put(dir("a"), "limit", "")
	put(dir("b"), "limit", "")
	run("Go wrong", options{On: "here"}, new(bytes.Buffer))
	if all := history(repo, time.Time{}); len(all) != 2 || all[1].State != "failed" {
		t.Error("a check does not count, and what failed does:", all)
	}
}

// A task that somebody goes on with ends twice.
func TestHistoryCountsOnce(t *testing.T) {
	world(t, "a")
	j := &Job{ID: "x", Repo: "/p", State: "failed", Started: noon, Ended: noon.Add(time.Minute)}
	j.remember()
	j.State, j.Ended = "done", noon.Add(3*time.Minute)
	j.remember()
	(&Job{ID: "y", Repo: "/q", State: "done"}).remember()
	if all := history("/p", noon); len(all) != 1 || all[0].State != "done" || all[0].Seconds != 180 {
		t.Error(all)
	}
}
