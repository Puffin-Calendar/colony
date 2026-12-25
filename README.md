# Colony

Type `colony` in a project. It opens Claude Code on the login with the most room, and Claude can hand tasks to your
other logins, to the cloud and to your other computers, all at the same time.

Colony itself uses no AI. It picks the login and the place by fixed rules, and Claude Code does the work.

## Start

    go build -o ~/.local/bin/colony .
    colony

The first time it asks which logins it may use, whether you want to add one or another computer, and does one tiny task
in every place to show that all works. `colony setup` asks again, `colony help` lists all commands.

You need Claude Code, git, and Go to build it. It runs on macOS and Linux; on Windows only inside WSL.

## What happens when you ask for something

1. Claude does small things in the chat. For the rest it runs `colony run "task"`, several at once.
2. Colony picks the place. Something that only this computer has: here. A project on GitHub: the cloud. Any other
   project: the least busy of your computers.
3. It picks the login. What is left of the five hours, times what is left of the week for each day until it resets,
   shared by the tasks that run there. 10% of each stays free for you.
4. The task gets its own copy of the project on its own branch, `colony/...`.
5. When it is done, Claude hears of it and tells you. Nothing is merged before you say so.

A login that runs out in the middle hands the task to the next one, which goes on from what is there.

## How the places talk with each other

Through git and plain text, nothing else. Here and over ssh Colony starts `claude -p` and reads what it prints. In the
cloud it starts `claude --cloud`; the last commit on the branch, named `Colony-Done`, holds the answer.

## Good to know

- A task starts from the last commit. It does not see changed files that are not committed.
- Before a login can use the cloud for a project, you tell Claude Code once that you trust that project. `colony setup`
  in the project asks for it. Colony never answers this for you.
- Your chat stays on its login. When that one is used up, `colony` opens a new chat on another.
- Settings are in `~/.local/share/colony/config.json`: `logins`, `computers`, `most` (tasks at once on one login) and
  `model`, the same for all logins.

## State

Tried for real on 24 December 2026: three logins at once on one Mac and in the cloud, messages to a running cloud task,
a chat that hands out tasks and merges them. Tried only with stand-ins (`go test`): another computer over ssh, and a
login that runs out in the middle.
