# Colony

A small Go program without packages from others. Keep it small: the one before it grew to 22,000 lines and was given up.

- `main.go` commands and opening the chat, `logins.go` usage and ranking, `places.go` this computer and ssh,
  `jobs.go` one task from start to end, `setup.go` onboarding, `store.go` files and locks.
- Nothing here may ask a model. Rules decide, and a rule that is not obvious says why in one line.
- Never answer a question of Claude Code that is meant for the person, such as whether they trust a folder.
- `go vet . && go test -race .` before each commit. The tests use stand-ins in `testdata/bin` for `claude` and `ssh`.
- Tests, reviews and the like belong to each project's own CLAUDE.md, not here.
