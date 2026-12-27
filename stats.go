package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// spent is what a Claude Code on this computer says it has used. The cloud and other computers do not say it.
type spent struct {
	Cost   float64 `json:",omitempty"` // dollars at the prices of the API; a plan is not billed for it
	Tokens int64   `json:",omitempty"`
}

// past is a task that has ended, as history.jsonl keeps it when the task itself is dropped.
type past struct {
	Ended                                       time.Time
	ID, Repo, Title, Where, Login, Model, State string
	Seconds                                     float64
	spent
}

// remember adds a line to the history. Lines are written whole, so tasks that end together need no lock.
func (j *Job) remember() {
	if j.State == "left" || j.Asked.Once {
		return // it may still go on, or was only a check
	}
	b, _ := json.Marshal(past{j.Ended, j.ID, j.Repo, title(j.Task), j.Where, j.Login, j.model(), j.State, j.Ended.Sub(j.Started).Seconds(), j.Spent})
	f, err := os.OpenFile(home("history.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s is missing in the history: %v\n", j.ID, err)
	}
}

// history gives the tasks of a project that ended since then, the oldest first. One that ended more than once, as
// somebody went on with it, counts as it ended last.
func history(repo string, since time.Time) (all []past) {
	b, _ := os.ReadFile(home("history.jsonl"))
	for _, line := range bytes.Split(b, []byte("\n")) {
		var p past
		if json.Unmarshal(line, &p) != nil || p.Repo != repo || p.Ended.Before(since) {
			continue
		}
		all = append(slices.DeleteFunc(all, func(x past) bool { return x.ID == p.ID }), p)
	}
	return all
}

const days = 30

// stats shows how long the tasks of a project took and what they used: first for each place and model, then the last ones.
func stats(out io.Writer) error {
	wd, _ := os.Getwd()
	repo, err := project(wd)
	if err != nil {
		return err
	}
	all := history(repo, time.Now().AddDate(0, 0, -days))
	if len(all) == 0 {
		fmt.Fprintf(out, "No task of this project has ended in the last %d days.\n", days)
		return nil
	}
	groups, names := map[string][]past{}, []string{}
	for _, p := range all {
		n := fmt.Sprintf("%-12s %-10s", p.Where, p.Model)
		if groups[n] == nil {
			names = append(names, n)
		}
		groups[n] = append(groups[n], p)
	}
	slices.Sort(names)
	fmt.Fprintf(out, "The last %d days in this project\n\n%-12s %-10s %5s %5s %8s %8s %9s %8s\n", days, "place", "model", "tasks", "done", "median", "longest", "cost", "tokens")
	for _, n := range names {
		var took []float64
		var sum spent
		done := 0
		for _, p := range groups[n] {
			sum.Cost, sum.Tokens = sum.Cost+p.Cost, sum.Tokens+p.Tokens
			if p.State == "done" { // how long a task took that did not get there says nothing
				done++
				took = append(took, p.Seconds)
			}
		}
		slices.Sort(took)
		median, longest := "-", "-"
		if done > 0 {
			median, longest = span((took[(done-1)/2]+took[done/2])/2), span(took[done-1])
		}
		fmt.Fprintf(out, "%s %5d %5d %8s %8s %v\n", n, len(groups[n]), done, median, longest, sum)
	}
	fmt.Fprintln(out)
	for _, p := range all[max(0, len(all)-10):] {
		fmt.Fprintf(out, "%s  %-7s %8s  %-12s %-12s %v  %s\n", p.Ended.Local().Format("2 Jan 15:04"), p.State, span(p.Seconds), p.Where, p.Login, p.spent, p.Title)
	}
	fmt.Fprintln(out, "\nTime counts from giving the task to its end, with waiting. Cost is what the API would charge; your plan is not billed\nfor it. Only tasks on this computer say what they used.")
	return nil
}

func span(seconds float64) string { return (time.Duration(seconds) * time.Second).String() }

func (s spent) String() string {
	if s.Tokens == 0 {
		return fmt.Sprintf("%9s %8s", "-", "-")
	}
	return fmt.Sprintf("%9s %7.1fk", fmt.Sprintf("$%.2f", s.Cost), float64(s.Tokens)/1000)
}
