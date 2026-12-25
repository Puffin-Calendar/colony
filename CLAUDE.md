# Colony

A small Go program without packages from others. Keep it small: the one before it grew to 22,000 lines and was given up.

- `main.go` commands and opening the chat, `logins.go` usage and ranking, `places.go` this computer and ssh,
  `jobs.go` one task from start to end, `setup.go` onboarding, `store.go` files and locks.
- Nothing here may ask a model. Rules decide, and a rule that is not obvious says why in one line.
- Work must never be lost. Remove a copy or a branch only when git has said that its work is somewhere else; an error is
  not an answer.
- `go vet . && go test -race .` before each commit. The tests use stand-ins in `testdata/bin` for `claude` and `ssh`.
- Tests, reviews and the like belong to each project's own CLAUDE.md, not here.
