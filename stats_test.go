package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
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

func TestCloudCost(t *testing.T) {
	world(t, "a")
	fast(t)
	j, _ := must(t, "Add a line", options{})
	// 100 and 500000 for five minutes and 500000 for an hour at $4, 1 million again at $0.20, 100000 written at $20
	if got := j.Spent.dollars(); got != "~$8.70" || j.Spent.Out != 100007 || j.Answer != "the cloud did it" {
		t.Error("the cost of the cloud:", got, j.Spent, j.Answer)
	}
	if j.Week != [2]float64{50, 50} {
		t.Error("its account had half of the week left all the time:", j.Week)
	}
	if _, used := counted("x\n" + usedMark + "claude-opus-5-6 1 2 3 4"); used != (spent{}) {
		t.Error("half a line counts nothing:", used)
	}
	// What the cloud is told to run, on records like those of Claude Code.
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq here; the cloud has it")
	}
	records := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "p")
	os.MkdirAll(records, 0o700)
	put(records, "s.jsonl", `{"type":"user","message":{"role":"user","content":"hi"}}
{"message":"text"}
{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-6","usage":{"input_tokens":5,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":4},"cache_read_input_tokens":7,"output_tokens":1}}}
{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-6","usage":{"input_tokens":5,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":4},"cache_read_input_tokens":7,"output_tokens":9}}}
{"type":"assistant","message":{"id":"m2","model":"<synthetic>","usage":{"output_tokens":99}}}
`)
	if b, err := exec.Command("sh", "-c", counts).CombinedOutput(); string(b) != usedMark+"claude-opus-5-6 5 10 4 7 9\n" {
		t.Error("a message counts once:", string(b), err)
	}
}

func TestTime(t *testing.T) {
	world(t, "a")
	fast(t)
	t.Setenv("FAKE_WORK", "1")
	j, _ := must(t, "Add a line", options{On: "here"})
	if c := j.Spent.Commands; c < 900*time.Millisecond || c > j.Ended.Sub(j.Began) {
		t.Error("it waited a second for a command:", c)
	}
	if len(j.Steps) != 1 {
		t.Error("it made one commit:", j.Steps)
	}
	// Dates an hour further apart than the clock that stands still in a sleep.
	now := time.Now()
	if s := slept(now.Round(0).Add(-time.Hour), now); s != 0 || slept(now, now.Add(time.Hour)) != 0 {
		t.Error("nobody slept:", s)
	}
	slow := &Job{ID: "x", Where: "here", Started: noon, Began: noon, Ended: noon.Add(3 * time.Hour), Away: 2 * time.Hour, State: "done"}
	var out bytes.Buffer
	if slow.details(&out); slow.took() != time.Hour || !strings.Contains(out.String(), "1h0m0s at work") || !strings.Contains(out.String(), "not counted: 2h0m0s") {
		t.Error("the sleep counts:", slow.took(), out.String())
	}
	// Somebody goes on with it an hour after its last word.
	j.State = "failed"
	log := home("jobs", j.ID+".a.jsonl")
	os.Chtimes(log, now, now.Add(-time.Hour))
	if err := j.do(new(bytes.Buffer)); err != nil || j.Away < time.Hour || j.took() > time.Minute {
		t.Error("the hour in which nobody was at work counts:", err, j.Away, j.took())
	}
	// The cloud ended it an hour ago, and nobody was awake here to see it.
	c := &Job{ID: "c", Where: "cloud", Repo: j.Repo, Branch: j.Branch, Base: j.Base, Started: now.Add(-2 * time.Hour), Began: now.Add(-2 * time.Hour), ended: now.Add(-time.Hour)}
	if c.finish(nil, new(bytes.Buffer)); c.took() != time.Hour {
		t.Error("it took the cloud an hour:", c.took())
	}
}
