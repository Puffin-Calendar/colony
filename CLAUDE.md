# Colony

A small Go program without packages from others. Keep it small: the one before it grew to 22,000 lines and was given up.

- `main.go` commands and opening the chat, `logins.go` the accounts and their names, `usage.go` what is
  left on each, `rank.go` which one gets work, `jobs.go` one task from start to end,
  `copy.go` the copy it works in, `clean.go` which finished tasks can go,
  `stats.go` what tasks took and used, `setup.go` onboarding, `share.go` the settings of one account for another, `store.go`
  files and locks. For other computers: `order.go` the side that gives tasks, `lend.go` the side that does them,
  `autostart.go` its start with the computer. `install.sh` is for people without Go.
- Nothing here may ask a model. Rules decide, and a rule that is not obvious says why in one line.
- `rank.go` stays pure: numbers and the time go in, an order comes out. A new rule for choosing goes there, with a test in
  plain numbers, and never reads a file or starts a program.
- People read "account" and the name from `named`. Records, orders and `rank.go` use the id, the old name of the folder
  (`"name"` in `config.json`), which never changes. No email goes to another computer.
- What a person keeps free on an account (`Keep`) holds at the start of a task and while it works. Only they allow more.
- Asking an account for its numbers starts Claude Code twice and takes seconds. Only `logins` in `usage.go` does it, and
  every caller says how old the numbers may be. Nothing new may make `colony` ask before it opens a chat.
- Files that several colonies change go through `change` in `store.go`, the settings through `settings`. Both hold the
  lock, so ask the person before, not inside.
- One chat leads and all tasks are its own: a task gives no tasks to others and says something only when it ends. Whatever
  is new must not write to the chat while the person talks there.
- Work must never be lost. Remove a copy or a branch only when git has said that its work is somewhere else; an error is
  not an answer.
- A computer that lends itself runs only what one of its known keys has signed: for this project, for this computer,
  once. `open` in `lend.go` is the one place that decides it. Whatever changes there needs a test that tries to get past.
- `go vet . && go test -race .` before each commit. The tests use stand-ins in `testdata/bin` for `claude` and for what
  starts programs with the computer, so that no test reaches a real account or the real system.
- Tag `v1.2.3` on `main` and GitHub builds and releases it; `install.sh` takes the newest release.
- Tests, reviews and the like belong to each project's own CLAUDE.md, not here.
