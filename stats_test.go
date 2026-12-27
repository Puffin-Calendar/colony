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
		if err := stats("", &out); err != nil {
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
	var one bytes.Buffer
	if err := stats(j.ID, &one); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"account    a\n", "opus  big-1", "$0.25", "1.1k read, 500 read again from the cache, 400 written", "1 file changed", "at work", "Add a line", "did it"} {
		if !strings.Contains(one.String(), want) {
			t.Errorf("no %q in:\n%s", want, one.String())
		}
	}
	if stats("nothing", &one) == nil {
		t.Error("there is no such task")
	}
	must(t, "Check. Change no file.", options{On: "here", Once: true})
	put(dir("a"), "limit", "")
	put(dir("b"), "limit", "")
	run("Go wrong", options{On: "here"}, new(bytes.Buffer))
	all := history(repo)
	if len(all) != 2 || all[1].State != "failed" || all[1].Why == "" || strings.Join(all[1].Tried, " ") != "a b" {
		t.Error("a check does not count, and what failed does, with the reason and both logins:", all)
	}
}

func TestDollars(t *testing.T) {
	for s, want := range map[spent]string{{}: "-", {Cost: 0.001, Out: 1}: "<$0.01", {Cost: 1.234, Out: 1}: "$1.23"} {
		if got := s.dollars(); got != want {
			t.Errorf("%v is %s, want %s", s, got, want)
		}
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
	if all := history("/p"); len(all) != 1 || all[0].State != "done" || all[0].took() != 3*time.Minute {
		t.Error(all)
	}
}
