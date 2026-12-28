package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// spent is what a Claude Code here says it has used, or what the cloud counts. Other computers do not say it.
type spent struct {
	Cost            float64       // dollars at the prices of the API; a plan is not billed for it
	In, Cached, Out int64         // tokens: read for the first time, read again from the cache, and written
	Model           string        // the full name of the one that cost most
	Commands        time.Duration // of its time, how long it waited for commands; known only here
	About           bool          // counted by us, which misses a little
}

func (s spent) tokens() int64 { return s.In + s.Cached + s.Out }

func (s spent) plus(t spent) spent {
	return spent{s.Cost + t.Cost, s.In + t.In, s.Cached + t.Cached, s.Out + t.Out, cmp.Or(t.Model, s.Model), s.Commands + t.Commands, s.About || t.About}
}

// counts is a command that adds up the tokens in the records that Claude Code keeps, for each model: read for the first
// time, put into the cache, how much of that for an hour, read again from there, and written. A message has several lines.
const counts = `find ~/.claude/projects -name '*.jsonl' -exec cat {} + | jq -rn '[inputs.message? | select(.usage? and (.model | startswith("claude")))] ` +
	`| group_by(.id) | map(max_by(.usage.output_tokens) | .usage + {model}) | group_by(.model)[] | "` + usedMark + `\(.[0].model) ` +
	`\(map(.input_tokens) | add // 0) \(map(.cache_creation_input_tokens) | add // 0) \(map(.cache_creation.ephemeral_1h_input_tokens) | add // 0) ` +
	`\(map(.cache_read_input_tokens) | add // 0) \(map(.output_tokens) | add // 0)"'`

const usedMark = "Colony-Used: "

// prices are dollars for a million tokens: read, read again from the cache, written. They are those of 27 December 2026 from
// platform.claude.com/docs/en/about-claude/pricing. A model that is not here gets no cost, only its tokens.
var prices = map[string][3]float64{
	"claude-fable-5-2":  {8, 0.2, 40},
	"claude-opus-5-6":   {4, 0.2, 20},
	"claude-opus-5-5":   {4, 0.2, 20},
	"claude-sonnet-5-6": {2, 0.1, 10},
	"claude-sonnet-5-5": {2, 0.1, 10},
}

// counted takes what counts has printed out of an answer from the cloud.
func counted(answer string) (rest string, used spent) {
	var lines []string
	for _, line := range strings.Split(answer, "\n") {
		var model string
		var in, cache, hour, again, out int64
		text, ok := strings.CutPrefix(strings.TrimSpace(line), usedMark)
		if !ok {
			lines = append(lines, line)
		} else if n, _ := fmt.Sscan(text, &model, &in, &cache, &hour, &again, &out); n == 6 && min(in, cache, hour, again, out, cache-hour) >= 0 {
			p := prices[model]
			cost := (p[0]*(float64(in)+1.25*float64(cache-hour)+2*float64(hour)) + p[1]*float64(again) + p[2]*float64(out)) / 1e6
			used = used.plus(spent{Cost: cost, In: in + cache, Cached: again, Out: out, Model: model, About: true})
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), used
}

// step is a commit of a task.
type step struct {
	At   time.Time
	What string
}

// steps are the commits that a task made, as long as its branch is there.
func (j Job) steps() (all []step) {
	log, _ := git(j.Repo, "log", "--reverse", "--first-parent", "--format=%at %s", j.Base+".."+j.Branch, "--")
	for _, line := range strings.Split(log, "\n") {
		at, what, _ := strings.Cut(line, " ")
		if sec, err := strconv.ParseInt(at, 10, 64); err == nil && len(all) < 50 {
			all = append(all, step{time.Unix(sec, 0), title(what)})
		}
	}
	return all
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
	fmt.Fprintln(out, "\n`colony stats <task>` shows all of one task. Time counts from giving a task to its end, without the time this\ncomputer slept. Cost is what the API would charge, and your plan is not billed for it. With ~ it is counted in the cloud,\na few percent too low.")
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
		work := max(0, j.Ended.Sub(j.Began)-j.Away).Round(time.Second)
		line("", fmt.Sprintf("%v until it began, %v at work", j.Began.Sub(j.Started).Round(time.Second), work))
		if c := j.Spent.Commands.Round(time.Second); c > 0 {
			line("", fmt.Sprintf("of that %v for commands such as tests, %v for Claude to think and write", c, max(0, work-c)))
		}
	}
	if s := j.Away.Round(time.Second); s > 0 {
		line("", fmt.Sprintf("not counted: %v in which this computer slept or nobody was at work on it", s))
	}
	if s := j.Spent; s.tokens() > 0 {
		line("cost", s.dollars())
		line("tokens", fmt.Sprintf("%s read, %s read again from the cache, %s written", count(s.In), count(s.Cached), count(s.Out)))
	}
	if j.Week[0] > 0 {
		line("week", fmt.Sprintf("its account went from %.0f%% to %.0f%% left, with all else that ran there", j.Week[0], j.Week[1]))
	}
	line("changed", cmp.Or(j.Changed, map[string]string{"done": "no file"}[j.State]))
	line("branch", j.Branch)
	line("session", j.URL)
	if len(j.Steps) == 0 {
		j.Steps = j.steps()
	}
	if len(j.Steps) > 0 {
		fmt.Fprintln(out, "\nIts commits, and the time since the one before:")
	}
	for before := j.Began; len(j.Steps) > 0; j.Steps = j.Steps[1:] {
		s := j.Steps[0]
		fmt.Fprintf(out, "  %s %9v  %s\n", s.At.Local().Format("2 Jan 15:04"), max(0, s.At.Sub(before)).Round(time.Second), s.What)
		before = s.At
	}
	fmt.Fprintf(out, "\nWhat it was given:\n%s\n", j.Task)
	if j.Answer != "" {
		fmt.Fprintf(out, "\nWhat it answered:\n%s\n", j.Answer)
	}
}

func (s spent) dollars() string {
	about := map[bool]string{true: "~"}[s.About]
	if s.Cost == 0 {
		return "-"
	} else if s.Cost < 0.005 {
		return "<$0.01" // and not nothing
	}
	return fmt.Sprintf("%s$%.2f", about, s.Cost)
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
