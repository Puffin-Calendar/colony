// Colony opens Claude Code on the login with the most room and lets it hand tasks to your other logins and to the cloud.
// It decides by fixed rules: nothing in here asks a model.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const help = `colony                     open Claude Code here, on the login with the most room
colony -c                  go on with the last chat of this folder
colony run "task"          do a task beside the chat, in a copy of its own; ends when the task is done
    --on here|cloud        where; without it the cloud when the project is on GitHub, else here
    --login name           which login; without it the one with the most room
    --model name           which model, only with --on here
colony where               what is left on each login, and how busy this computer is
colony jobs                what runs, what is done
colony stop <job>          end a task that runs here; its copy stays
`

func main() {
	args := os.Args[1:]
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "--help" && args[0] != "-h" {
		fail(open(args))
		return
	}
	switch args[0] {
	case "run":
		var o options
		var words []string
		for i := 1; i < len(args); i++ {
			to := map[string]*string{"--on": &o.on, "--login": &o.login, "--model": &o.model}[args[i]]
			if to != nil && i+1 < len(args) {
				i++
				*to = args[i]
			} else {
				words = append(words, args[i])
			}
		}
		task := strings.TrimSpace(strings.Join(words, " "))
		if task == "" || task == "-" {
			b, _ := io.ReadAll(os.Stdin)
			task = strings.TrimSpace(string(b))
		}
		if task == "" || o.on != "" && o.on != "here" && o.on != "cloud" {
			fail(fmt.Errorf("%s", help))
		}
		fail(run(task, o, os.Stdout))
	case "where":
		where(os.Stdout)
	case "jobs":
		for _, j := range jobs() {
			fmt.Printf("%-8s %6s  %-5s %-12s %s  %s\n", j.State, took(&j), j.Where, j.Login, j.ID, j.URL)
		}
	case "stop":
		for _, j := range jobs() {
			if len(args) > 1 && j.ID == args[1] && j.State == "running" {
				fail(syscall.Kill(j.Pid, syscall.SIGTERM))
				if j.URL != "" {
					fmt.Println("Colony no longer waits for it. The cloud session itself goes on until you end it: " + j.URL)
				}
				return
			}
		}
		fail(fmt.Errorf("no running job of that name; `colony jobs` shows them"))
	case "_usage":
		refresh(logins())
	case "_hello":
		b, _ := json.Marshal(map[string]string{"systemMessage": os.Getenv("COLONY_HELLO")})
		fmt.Println(string(b))
	default:
		fmt.Print(help)
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const brief = `The person opened you with Colony. Besides your own tools you can hand tasks to their other logins and to the cloud, where they run at the same time as you and use up none of this login:

    %[1]s run "<the task>"

Call it with run_in_background; you hear when it ends, and its output says what came out and on which branch. The one who does the task sees neither this chat nor uncommitted files, so write down all it needs. Without --on it goes to the cloud when the project is on GitHub. That is right for most tasks. Take --on here when a task needs something only this computer has, such as a database, a sign-in or files outside git.
Hand over what stands on its own and takes more than a few minutes, several at once when they touch different files. Do small things and what needs this chat yourself. When one is done, say what came out in a few words; bring its branch in when the person wants it. ` + "`%[1]s where`" + ` shows what is left on each login, ` + "`%[1]s jobs`" + ` what runs.`

// open becomes Claude Code: after this line Colony itself is gone from the screen and from memory.
func open(args []string) error {
	bin, err := exec.LookPath("claude")
	if err != nil {
		return fmt.Errorf("Claude Code is not installed here: https://code.claude.com/docs/en/setup")
	}
	self, _ := os.Executable()
	here, _ := os.Getwd()
	last := map[string]string{}
	load("last.json", &last)
	ls := fresh(time.Hour)
	order := rank(ls, running(), time.Now())
	if slices.ContainsFunc(args, func(a string) bool { return slices.Contains([]string{"-c", "--continue", "-r", "--resume"}, a) }) {
		for _, l := range ls { // a chat stays with the login it was made on
			if l.Name == last[here] {
				order = []Login{l}
			}
		}
	}
	if len(order) == 0 {
		where(os.Stderr)
		return fmt.Errorf("no login has room now")
	}
	l := order[0]
	last[here] = l.Name
	save("last.json", last)
	again := exec.Command(self, "_usage") // the next start has new numbers without waiting for them
	again.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	again.Start()
	allow := []string{}
	for _, w := range []string{"run", "where", "jobs", "stop"} {
		allow = append(allow, "Bash("+self+" "+w+":*)")
	}
	set, _ := json.Marshal(map[string]any{
		"permissions": map[string]any{"allow": allow},
		"hooks":       map[string]any{"SessionStart": []any{map[string]any{"matcher": "startup", "hooks": []any{map[string]any{"type": "command", "command": "'" + self + "' _hello"}}}}},
	})
	hello := fmt.Sprintf("Colony: login %s, %.0f%% of its five hours and %.0f%% of its week left. What do you want to work on today?", l.Name, l.Five, l.Week)
	full := append([]string{"claude", "--settings", string(set), "--append-system-prompt", fmt.Sprintf(brief, self)}, args...)
	return syscall.Exec(bin, full, l.env("COLONY_HELLO="+hello))
}

func where(out io.Writer) {
	now, n := time.Now(), running()
	ls := fresh(2 * time.Minute)
	for _, l := range append(rank(ls, n, now), slices.DeleteFunc(slices.Clone(ls), func(l Login) bool { return l.room(n[l.Name], now) > 0 })...) {
		if l.Read.IsZero() {
			fmt.Fprintf(out, "%-12s not signed in, or it did not answer\n", l.Name)
			continue
		}
		fmt.Fprintf(out, "%-12s five hours %3.0f%% left, new at %s   week %3.0f%% left, new %s   %d running\n", l.Name, l.Five, l.FiveR.Local().Format("15:04"), l.Week, l.WeekR.Local().Format("Mon 15:04"), n[l.Name])
	}
	if b, err := exec.Command("uptime").Output(); err == nil {
		_, load, _ := strings.Cut(string(b), "load average")
		fmt.Fprintf(out, "this computer: %d cores, load%s", runtime.NumCPU(), strings.TrimLeft(load, "s"))
	}
}

// stopWith ends a worker together with us, also when somebody presses Ctrl-C.
func stopWith(pid int) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-c
		syscall.Kill(-pid, syscall.SIGTERM)
		os.Exit(130)
	}()
}
