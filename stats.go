package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// spent is what a Claude Code on this computer says it has used. The cloud and other computers do not say it.
type spent struct {
	Cost            float64 // dollars at the prices of the API; a plan is not billed for it
	In, Cached, Out int64   // tokens: read for the first time, read again from the cache, and written
	Model           string  // the full name of the one that cost most
}

func (s spent) tokens() int64 { return s.In + s.Cached + s.Out }

func (s spent) plus(t spent) spent {
	return spent{s.Cost + t.Cost, s.In + t.In, s.Cached + t.Cached, s.Out + t.Out, cmp.Or(t.Model, s.Model)}
}

// remember adds the task to the history, one line that stays when the task is dropped. Lines are written whole, so tasks
// that end together need no lock.
func (j Job) remember() {
	if j.State == "left" || j.Asked.Once {
		return // it may still go on, or was only a check
	}
	j.Asked.Model = j.model()
	b, _ := json.Marshal(j)
	f, err := os.OpenFile(home("history.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s is missing in the history: %v\n", j.ID, err)
	}
}

// history gives the tasks of a project that have ended, the oldest first. One that ended more than once, as somebody
// went on with it, counts as it ended last.
func history(repo string) (all []Job) {
	b, _ := os.ReadFile(home("history.jsonl"))
	last := map[string]int{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var j Job
		if json.Unmarshal(line, &j) == nil && j.Repo == repo {
			last[j.ID] = len(all)
			all = append(all, j)
		}
	}
	i := -1
	return slices.DeleteFunc(all, func(j Job) bool { i++; return last[j.ID] != i })
}

const days = 30

// stats shows what the tasks of a project took: added up and one by one, or all that is known of a single one.
func stats(id string, out io.Writer) error {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return err
	}
	all := history(repo)
	if id != "" {
		i := slices.IndexFunc(all, func(j Job) bool { return j.ID == id })
		if i < 0 {
			return fmt.Errorf("no task called %q has ended in this project; `colony stats` lists them", id)
		}
		all[i].details(out)
		return nil
	}
	since := time.Now().AddDate(0, 0, -days)
	all = slices.DeleteFunc(all, func(j Job) bool { return j.Ended.Before(since) })
	if len(all) == 0 {
		fmt.Fprintf(out, "No task of this project has ended in the last %d days.\n", days)
		return nil
	}
	name, wide := labels()
	fmt.Fprintf(out, "The last %d days in this project\n", days)
	sums(out, "place and model", all, func(j Job) string { return fmt.Sprintf("%-10s %s", j.Where, j.Asked.Model) })
	sums(out, "account", all, func(j Job) string { return cmp.Or(name(j.Login), "-") })
	fmt.Fprintf(out, "\n%-12s  %-7s %8s  %-10s %-*s %-8s %7s  %s\n", "ended", "state", "time", "place", wide, "account", "model", "cost", "task")
	for _, j := range all[max(0, len(all)-20):] {
		fmt.Fprintf(out, "%-12s  %-7s %8v  %-10s %-*s %-8s %7s  %s\n%*s%s\n", j.Ended.Local().Format("2 Jan 15:04"), j.State, j.took(), j.Where,
			wide, cmp.Or(name(j.Login), "-"), j.Asked.Model, j.Spent.dollars(), title(j.Task), 61+wide, "", j.ID)
	}
	fmt.Fprintln(out, "\n`colony stats <task>` shows all of one task. Time counts from giving a task to its end. Cost is what the API would\ncharge, and your plan is not billed for it. Only tasks on this computer say what they used.")
	return nil
}

// sums adds up the tasks that have the same name.
func sums(out io.Writer, what string, all []Job, name func(Job) string) {
	groups, names := map[string][]Job{}, []string{}
	for _, j := range all {
		n := name(j)
		if groups[n] == nil {
			names = append(names, n)
		}
		groups[n] = append(groups[n], j)
	}
	slices.Sort(names)
	fmt.Fprintf(out, "\n%-24s %5s %5s %8s %8s %8s %8s\n", what, "tasks", "done", "median", "longest", "cost", "tokens")
	for _, n := range names {
		var took []time.Duration
		var used spent
		for _, j := range groups[n] {
			used = used.plus(j.Spent)
			if j.State == "done" { // how long a task took that did not get there says nothing
				took = append(took, j.took())
			}
		}
		slices.Sort(took)
		median, longest := "-", "-"
		if k := len(took); k > 0 {
			median, longest = ((took[(k-1)/2] + took[k/2]) / 2).Round(time.Second).String(), took[k-1].String()
		}
		fmt.Fprintf(out, "%-24s %5d %5d %8s %8s %8s %8s\n", n, len(groups[n]), len(took), median, longest, used.dollars(), count(used.tokens()))
	}
}

func (j Job) details(out io.Writer) {
	line := func(what, text string) {
		if text != "" {
			fmt.Fprintf(out, "%-10s %s\n", what, text)
		}
	}
	line("task", j.ID)
	line("state", j.State)
	line("why", j.Why)
	line("place", j.Where)
	name, _ := labels()
	var on []string
	for _, id := range j.Tried {
		on = append(on, name(id))
	}
	line("account", strings.Join(on, ", then ")) // the last one ended it
	line("model", strings.TrimSpace(j.Asked.Model+"  "+j.Spent.Model))
	line("given", j.Started.Local().Format("Mon 2 Jan 15:04:05"))
	line("time", j.took().String())
	if !j.Began.IsZero() {
		line("", fmt.Sprintf("%v until it began, %v at work", j.Began.Sub(j.Started).Round(time.Second), j.Ended.Sub(j.Began).Round(time.Second)))
	}
	if s := j.Spent; s.tokens() > 0 {
		line("cost", s.dollars())
		line("tokens", fmt.Sprintf("%s read, %s read again from the cache, %s written", count(s.In), count(s.Cached), count(s.Out)))
	}
	line("changed", cmp.Or(j.Changed, map[string]string{"done": "no file"}[j.State]))
	line("branch", j.Branch)
	line("session", j.URL)
	fmt.Fprintf(out, "\nWhat it was given:\n%s\n", j.Task)
	if j.Answer != "" {
		fmt.Fprintf(out, "\nWhat it answered:\n%s\n", j.Answer)
	}
}

func (s spent) dollars() string {
	if s.tokens() == 0 {
		return "-"
	} else if s.Cost < 0.005 {
		return "<$0.01" // and not nothing
	}
	return fmt.Sprintf("$%.2f", s.Cost)
}

// count writes a number of tokens the short way.
func count(n int64) string {
	switch {
	case n == 0:
		return "-"
	case n < 1000:
		return fmt.Sprint(n)
	case n < 1e6:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1e6)
}
