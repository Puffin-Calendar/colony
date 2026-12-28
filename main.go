// Colony opens Claude Code on the account with the most room, and lets it hand tasks to the person's other accounts, to the
// cloud and to their other computers. It decides by fixed rules: nothing in here asks a model.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const help = `colony                     open Claude Code here, on the account with the most room
colony -c                  go on with the last chat of this folder
colony setup               choose accounts, add or rename one, add a computer
colony computer            print the line that adds another computer to this project
colony lend                on that computer: do tasks for this one; "colony lend off" ends it
colony check               do one tiny task in every place, to see that all works
colony where               what is left on each account, and what each computer does
colony stats [<task>]      what the tasks of this project took: time, account, model and cost, or all of one task
colony login [<account>]   add an account, or sign in to one again
colony rename <account> <new name>   the name that you see and type
colony keep <account> <n>  tasks leave n percent of this account free, 0 for nothing
colony version

What the chat uses:
colony run "task"          do a task beside the chat, on a branch of its own; ends when the task is done
    --on <place>           cloud, here, or a computer; without it the cloud for a project on GitHub, else here while there is room
    --account <name>       its name or email; without it the one with the most room
    --use-kept             it may use what you keep free on an account
    --model <name>         without it the one in Colony's settings, the newest Opus
colony jobs                the tasks of this project
colony tell <task> "..."   give a task that is at work a message
colony again <task>        go on with a task that ended early, from where it stood
colony stop <task>         end a task
colony drop <task>         remove its copy and its branch, everywhere
colony clean               drop the tasks that are done and merged, and say why others stay; each new chat does it too
`

func main() {
	args := os.Args[1:]
	fail(load("config.json", new(Config))) // or a slip in it would look like no settings at all
	if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
		args = args[1:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && !slices.Contains([]string{"--help", "-h", "--version"}, args[0]) {
		fail(open(args))
		return
	}
	text := func(from int) string { return strings.TrimSpace(strings.Join(args[min(from, len(args)):], " ")) }
	task := func() *Job {
		j, err := find(append(args, "")[1])
		if fail(err); j.lent() {
			fail(fmt.Errorf("another computer gave this task, so that one decides about it"))
		}
		return j
	}
	switch args[0] {
	case "run":
		o, t, err := request(args[1:])
		fail(err)
		fail(o.account())
		if t == "" || t == "-" {
			b, _ := io.ReadAll(os.Stdin)
			t = strings.TrimSpace(string(b))
		}
		if t == "" {
			fail(fmt.Errorf("which task?"))
		}
		_, err = run(t, o, os.Stdout)
		if s := warning(logins(10*time.Minute), time.Now()); s != "" {
			fmt.Println(s)
		}
		fail(err)
	case "again":
		fail(task().do(os.Stdout))
	case "tell":
		fail(task().tell(text(2)))
	case "stop":
		fail(task().stop(os.Stdout))
	case "drop":
		j := task()
		if j.State == "running" || j.State == "waiting" {
			fail(fmt.Errorf("it still runs"))
		}
		fail(j.drop())
		j.forget()
	case "stats":
		fail(stats(text(1), os.Stdout))
	case "clean":
		fail(clean(os.Stdout))
	case "jobs":
		wd, _ := os.Getwd()
		repo, err := project(wd)
		fail(err)
		name, wide := labels()
		for _, j := range jobs() {
			if j.Repo != repo {
				continue
			}
			fmt.Printf("%-8s %7v  %-12s %-*s %s  %s\n", j.State, j.took(), j.Where, wide, name(j.Login), j.ID, j.URL)
		}
	case "where":
		where(os.Stdout)
	case "setup":
		fail(setup())
	case "computer":
		fail(computer())
	case "lend":
		fail(lend(text(1)))
	case "version", "--version":
		i, _ := debug.ReadBuildInfo()
		fmt.Println("colony", i.Main.Version)
	case "check":
		fail(check())
	case "login":
		fail(enter(text(1)))
	case "rename":
		fail(settings(func(c *Config) {
			ls := accounts()
			l, err := account(ls, append(args, "")[1])
			fail(err)
			fail(rename(ls, l.ID, text(2)))
			c.Logins = ls
		}))
	case "keep":
		n, err := strconv.ParseFloat(strings.TrimSuffix(text(2), "%"), 64)
		if err != nil || !(n >= 0 && n < 100) {
			fail(fmt.Errorf("how many percent? Such as: colony keep ana 10"))
		}
		fail(settings(func(c *Config) {
			l, err := account(accounts(), args[1])
			fail(err)
			c.Logins[slices.IndexFunc(c.Logins, func(x Login) bool { return x.ID == l.ID })].Keep = n
			fmt.Printf("Tasks leave %.0f%% of %s free, of its five hours and of its week.\n", n, l.Name)
		}))
	case "_usage":
		logins(0)
		clean(io.Discard) // what it cannot do now, the next chat that opens does
	case "_hello":
		b, _ := json.Marshal(map[string]string{"systemMessage": os.Getenv("COLONY_HELLO")})
		fmt.Println(string(b))
	case "help", "--help", "-h":
		fmt.Print(help)
	default:
		fail(fmt.Errorf("there is no command %q\n\n%s", args[0], help))
	}
}

func request(args []string) (o options, task string, err error) {
	var words []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--use-kept" {
			o.Kept = true
			continue
		}
		to := map[string]*string{"--on": &o.On, "--account": &o.Login, "--model": &o.Model}[args[i]]
		switch {
		case to != nil && i+1 < len(args):
			i++
			*to = args[i]
		case to != nil:
			return o, "", fmt.Errorf("%s needs a value", args[i])
		case len(args[i]) > 1 && args[i][0] == '-' && !strings.ContainsAny(args[i], " \n"):
			return o, "", fmt.Errorf("there is no option %s; a task that holds it goes in quotes", args[i])
		default:
			words = append(words, args[i])
		}
	}
	return o, strings.TrimSpace(strings.Join(words, " ")), nil
}

// account turns what the person calls an account into its id. The accounts of another computer are known only there.
func (o *options) account() error {
	if o.Kept && o.On != "" && o.On != "here" && o.On != "cloud" {
		return fmt.Errorf("%s decides itself what it keeps free: `colony keep` there", o.On)
	}
	if o.Login == "" {
		return nil
	} else if o.On != "" && o.On != "here" && o.On != "cloud" {
		if strings.Contains(o.Login, "@") {
			return fmt.Errorf("Colony sends no email to other computers: give the name that the account has on %s", o.On)
		}
		return nil
	}
	l, err := account(accounts(), o.Login)
	o.Login = l.ID
	return err
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const brief = `# Colony

The person opened you with Colony. Besides your own tools you can hand tasks to their other accounts, to the cloud and to their other computers. They run at the same time as you and use up nothing of this account:

    %[1]s run "<the task>"

Call it with run_in_background: you hear when the task ends, and the output says what came out and on which branch. Put a long task into a file and give it with <. Whoever does the task sees neither this chat nor uncommitted files, so write down all they need.

- Hand over what stands on its own and takes more than a few minutes, several at once when they touch different files. Do small things yourself, and what needs this chat.
- Without --on a project on GitHub goes to the cloud, which is right for most tasks. Take --on here when a task needs something that only this computer has, such as a database, a sign-in or files outside git, and --on with the name of another computer when the person wants it there.
- You hear once for each command, when it ends. Tasks that belong together go into one command, so that they do not break into the talk one by one: ` + "`%[1]s run \"<one>\" & %[1]s run \"<two>\" & wait`" + `. When the person changes their mind about a task at work, write to it: ` + "`%[1]s tell <task> \"...\"`" + `.
- Whoever does a task does not hand out others, and cannot ask you. What the person has told you and it needs to know goes into the task.
- When the person is in a hurry, split the work into more tasks that touch different files, and send them to the cloud: here there is room for a few only. The person may keep a part of an account free. Take --use-kept, which lets a task use that part, only when they have allowed it for this work.
- When a task is done, say in a few words what came out. Bring its branch in when the person says so, then ` + "`%[1]s drop <task>`" + `.
- ` + "`%[1]s where`" + ` shows accounts and computers, ` + "`%[1]s jobs`" + ` the tasks, ` + "`%[1]s help`" + ` the rest.`

// open becomes Claude Code: after its last line nothing of Colony is left on the screen or in memory.
func open(args []string) error {
	if err := claude(); err != nil {
		return err
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		return err
	}
	if len(config().Logins) == 0 {
		if err := setup(); err != nil {
			return err
		}
	}
	self, _ := os.Executable()
	wd, _ := os.Getwd()
	last := map[string]string{} // the id of the account of the last chat in each folder
	load("last.json", &last)
	ls := logins(time.Hour)
	on, _ := running()
	order := rank(ls, on, time.Now())
	if len(order) == 0 {
		order = rank(whole(ls), on, time.Now())
	}
	if slices.ContainsFunc(args, func(a string) bool { return slices.Contains([]string{"-c", "--continue", "-r", "--resume"}, a) }) {
		if i := slices.IndexFunc(ls, func(l Login) bool { return l.ID == last[wd] }); i >= 0 {
			order = ls[i : i+1] // a chat stays with the account it was made on
		}
	}
	if len(order) == 0 {
		where(os.Stderr)
		return fmt.Errorf("no account has room now")
	}
	l := ls[slices.IndexFunc(ls, func(l Login) bool { return l.ID == order[0].ID })]
	if l.Keep > 0 && !l.Read.IsZero() && l.low(time.Now()) && !yes(fmt.Sprintf("Account %s %s. Use that for this chat?", l.Name, l.reached()), false) {
		return fmt.Errorf("nothing opened, so that the %.0f%% of %s stay free", l.Keep, l.Name)
	}
	change("last.json", &last, func() { last[wd] = l.ID })
	if repo, err := project(wd); err == nil {
		if err := l.trust(repo); err != nil {
			fmt.Fprintln(os.Stderr, err) // then Claude Code asks
		}
	}
	again := exec.Command(self, "_usage") // so the next start has new numbers without waiting for them, and merged tasks go
	again.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	again.Start()

	settings, _ := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{"matcher": "startup",
		"hooks": []any{map[string]any{"type": "command", "command": quote(self) + " _hello"}}}}}})
	hello := fmt.Sprintf("Colony: account %s, %.0f%% of its five hours and %.0f%% of its week left. ", l.Name, l.Five, l.Week)
	if !l.SignInEnd.IsZero() && time.Until(l.SignInEnd) < 3*24*time.Hour {
		hello += "Its sign-in ends " + l.SignInEnd.Local().Format("Monday") + ": colony login " + l.Name + ". "
	}
	tell := leftover(wd)
	if s := warning(ls, time.Now()); s != "" {
		hello += s + " "
		tell += "\n- " + s + " Tell the person before you hand out much, and ask what can wait."
	}
	hello += "What do you want to work on today?"
	for _, f := range [][]string{{"--model", config().Model}, {"--permission-mode", config().Mode}} {
		if !slices.Contains(args, f[0]) {
			args = append(f, args...)
		}
	}
	full := []string{"claude", "--settings", string(settings), "--append-system-prompt", fmt.Sprintf(brief, self) + tell}
	return syscall.Exec(bin, append(full, args...), l.env("COLONY_HELLO="+hello))
}

// leftover names the tasks of this project that nobody waits for any more, because their chat was closed.
func leftover(wd string) (s string) {
	repo, _ := project(wd)
	for _, j := range jobs() {
		if j.State == "left" && j.Repo == repo && !j.lent() && time.Since(j.Started) < 7*24*time.Hour {
			s += fmt.Sprintf("\n- Nobody waits for the task %s any more (%s, %s). `again %[1]s` in the background goes on with it.", j.ID, j.Where, title(j.Task))
		}
	}
	return s
}

func where(out io.Writer) {
	ls := logins(2 * time.Minute)
	on, at := running()
	_, wide := labels()
	mail := 0
	for _, l := range ls {
		mail = max(mail, len(l.Email))
	}
	for _, l := range byRoom(ls, on, time.Now()) {
		fmt.Fprintf(out, "%-*s %-*s  %v   %d running\n", wide, l.Name, mail, l.Email, l, on[l.ID])
	}
	fmt.Fprintf(out, "%-*s %d running, room for %d\n", wide, "here", at["here"], max(0, places()-at["here"]))
	wd, _ := os.Getwd()
	repo, _ := project(wd)
	others, _ := computers(repo)
	for _, c := range others {
		fmt.Fprintf(out, "%-*s %s, heard of %v ago\n", wide, c.Name, c.Says, time.Since(c.Heard).Round(time.Minute))
	}
	if s := warning(ls, time.Now()); s != "" {
		fmt.Fprintln(out, s)
	}
}
