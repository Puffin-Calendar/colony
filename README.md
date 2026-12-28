# Colony

Type `colony` in a project. It opens Claude Code on the account with the most room, and Claude can hand tasks to your
other accounts, to the cloud and to your other computers, all at the same time.

Colony itself uses no AI. It picks the account and the place by fixed rules, and Claude Code does the work.

## Start

    curl -fsSL https://raw.githubusercontent.com/Puffin-Calendar/colony/main/install.sh | sh
    colony

The first line puts one program into `~/.local/bin`, after a check that it is the released one, and changes nothing else.
The same line brings a newer Colony later. With Go you can also take `go install github.com/Puffin-Calendar/colony@latest`.

The first time Colony shows the Claude accounts it found, and Enter takes them all. It asks whether you want to add
another computer, and does one tiny task in every place to show that all works. `colony setup` asks again, `colony help`
lists all commands.

You need git and Claude Code; when Claude Code is missing, Colony offers to install it. It runs on macOS and Linux. On
Windows it runs only inside WSL.

## Another account

`colony login` signs in to one more account. Each gets its name from its email: `ana@acme.example` is `ana`, and with
`ana@gmail.example` beside it they are `ana-acme` and `ana-gmail`. `colony rename ana-gmail "At home"` gives it another
name. Commands take the name or the email, and `colony login <account>` signs in to one again. Colony reads the email
from Claude Code's file on this computer and sends it nowhere. Claude sees it when it runs `colony where` in your chat.

It asks whether the new account should have the settings of your first one. Then it copies what you made yourself:
`settings.json`, `CLAUDE.md`, `keybindings.json`, skills, agents, commands, rules, output styles, themes and workflows.
It never copies sign-ins, chats or history, overwrites nothing, and says what it left out because it may be secret, such
as `env` in `settings.json`. Plugins come along by their names, and Claude Code fetches them. MCP servers do not: Claude
Code keeps them in the file with your account.

### Keep a part for yourself

    colony keep ana 10

Tasks then leave 10% of that account free, of its five hours and of its week. One that is at work there stops when it gets
to that point, and another account goes on with it. In the cloud Colony looks every five minutes, so it can go a little
further there. When nothing else is left, a new chat asks before it uses that part, and a task uses it only with `--use-kept`,
which Claude takes when you allow it. A chat that is open already is not stopped. `colony keep ana 0` ends it. Without this
command Colony keeps nothing free.

### When all gets used up

When the pace of this week would use up all accounts before the next one is new, `colony`, `colony where` and the end of a
task say so, with both days. Colony does not slow down by itself: you decide what can wait. It counts a percent of each
account as the same amount, so with plans of different sizes the day is rough.

## Another computer

In the project, type `colony computer`. It prints one line. Paste that line into a terminal on the other computer, on
Windows into WSL. It installs Colony there, and Claude Code when it is missing, opens the sign-in when there is none, gets
the project, and waits for tasks. If you like, it does so by itself from then on whenever that computer starts.

    colony run --on <computer> "task"

With `--account` it takes the name that the account has on that computer.

- git on the other computer must be able to push to the project. ssh between the computers is not needed.
- It does only what your first computer has signed, for that project and that computer, and each task once. The line you
  paste holds nothing secret: the public key and the address of the project.
- Whoever can read the project can read the tasks in it. Whoever can push to it can make a task stop or fake an answer, as
  with every branch, but cannot run anything on your computer.
- On Windows the start by itself needs systemd in WSL, and WSL itself starts only when you or Windows open it.
- `colony lend off` on that computer ends it.

## What happens when you ask for something

1. Claude does small things in the chat. For the rest it runs `colony run "task"`, several at once.
2. Colony picks the place. Something that only this computer has: here. A project on GitHub: the cloud. Any other
   project: here, and when this computer is full another one.
3. It picks the account. What is left of the five hours, times what is left of the week for each day until it resets,
   shared by the tasks that run there. So what would expire first is used first.
4. The task gets its own copy of the project on its own branch, `colony/...`.
   While it works, `colony tell <task>` brings it a message, wherever it runs. It reads that after the step it is at.
5. When it is done, Claude hears of it and tells you. Nothing is merged before you say so. Claude hears once for each
   command, so it starts tasks that belong together with one, and they report together. Who does a task gives no tasks to
   others: all goes through the chat that you talk with.
6. The copy goes when the task is done. Its branch and log go after the merge: each time you open a chat, Colony drops the
   tasks of the project that are done and merged, in the background. All others stay until `colony drop <task>`, also
   after a squashed merge, which git cannot tell from none. `colony clean` does the same at once and says why the others
   stay.

An account that runs out in the middle hands the task to the next one, which goes on from what is there. When none is left,
the task waits for the next five hours of one. When you closed the chat, or a whole week is used up, `colony again <task>`
goes on later. Colony never removes work that is not on a branch: when anything is in doubt it keeps the copy and says
where it is.

## How the places talk with each other

Through git and plain text, nothing else. Here Colony starts `claude -p` and reads what it prints. In the cloud it
starts `claude --cloud`; the last commit on the branch, named `Colony-Done`, holds the answer. A cloud task that has
pushed nothing for ten minutes gets a message that asks for it, and one more every half hour, as nothing else tells
Colony how far it is. After two silent hours a new session goes on from what was pushed. For another computer it puts a
small signed commit under `refs/colony/tasks/` in the project's remote. That computer looks there every ten seconds,
every minute when it is quiet, puts its own commit in that place to take the task, and answers as the cloud does.

## Good to know

- A task starts from the last commit. It does not see changed files that are not committed.
- **Claude Code works without asking you first**, in the chat and in tasks. It checks each step itself and stops what
  looks risky (its mode `auto`). In the setup you can turn these checks off, as with `--dangerously-skip-permissions`.
  Your deny rules hold either way. Colony also marks each project in which you use it as trusted, on each account that works
  there. So use it in projects whose code you know.
- Your chat stays on its account. When that one is used up, `colony` opens a new chat on another.
- `colony stats` shows the tasks of a project with their account, model, time and cost. `colony stats <task>` shows all of
  one: what it was given and answered, its commits with their times, how long commands such as tests took, what it
  changed, why it failed. Time in which this computer slept does not count, and a cloud task ends when the cloud was done.
  The cloud counts its own tokens at the end, and Colony turns them into a cost with the prices in `stats.go`; that is
  marked with ~ and a few percent too low. Tasks on other computers have no cost. Both read
  `history.jsonl` beside the settings. Each task that ends adds a line there, which stays on this computer.
- Settings are in `~/.local/share/colony/config.json`: `logins` (your accounts), `most` (tasks at once on one), `here` (tasks at once on this
  computer; without it a quarter of its cores), `model` and `mode`,
  the same for all accounts.

## State

Tried for real on 24 and 25 December 2026: three accounts at once on one Mac and in the cloud, messages to a running cloud
task, a chat that hands out tasks and merges them, a task that was stopped and went on. Also the install line's script on
Ubuntu and Alpine, and lending through GitHub between two Colonies on one Mac: a task, a message to it, a stop, going on,
and a forged order that was refused. Not tried yet: two real computers, and the start by itself after a restart. Tried
only with stand-ins (`go test`): an account that runs out in the middle, and signing in twice with one account.

## Change it

`go vet . && go test -race .` runs the tests. They use a stand-in for `claude` in `testdata/bin`, so they need no account and
cost nothing. GitHub runs them on macOS, on Linux and on Windows in WSL for each push.

## License

MIT, see [LICENSE](LICENSE). Colony is not made by Anthropic.
