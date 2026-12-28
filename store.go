package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

type Config struct {
	Logins []Login `json:"logins"`
	Most   int     `json:"most"`            // tasks at the same time on one account
	Here   int     `json:"here,omitempty"`  // tasks at the same time on this computer; 0 leaves it to its size
	Model  string  `json:"model"`           // the same on every account, whatever its own settings say
	Mode   string  `json:"mode"`            // Claude Code's permission mode; deny rules hold in every mode
	Me     string  `json:"me,omitempty"`    // what this computer is called where it lends itself
	Lends  []Lend  `json:"lends,omitempty"` // for whom it does so
}

const (
	checked = "auto"              // Claude Code checks each step itself, so a task that nobody watches does not wait
	free    = "bypassPermissions" // no checks at all
)

func config() (c Config) {
	load("config.json", &c)
	c.usual()
	return c
}

// settings changes the settings. All that changes them goes through here, so that two at once lose nothing.
func settings(f func(c *Config)) error {
	var c Config
	return change("config.json", &c, func() { c.usual(); f(&c) })
}

// usual fills in what nobody has chosen.
func (c *Config) usual() {
	if c.Most == 0 {
		c.Most = 5
	}
	if c.Model == "" {
		c.Model = "opus"
	}
	if c.Mode == "" {
		c.Mode = checked
	}
}

// home is Colony's own folder: settings, usage, one file for each task, and the copies the tasks work in.
func home(p ...string) string {
	h := os.Getenv("COLONY_DIR")
	if h == "" {
		u, _ := os.UserHomeDir()
		h = filepath.Join(u, ".local", "share", "colony")
	}
	return filepath.Join(append([]string{h}, p...)...)
}

// load reads a file of Colony into v. One that is not there yet leaves v as it is and is no error.
func load(name string, v any) error {
	b, err := os.ReadFile(home(name))
	if os.IsNotExist(err) {
		return nil
	} else if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", home(name), err)
	}
	return nil
}

// change loads a file into v, lets f change v and saves it, while no other colony does the same. A file that it cannot
// read stays as it is.
func change(name string, v any, f func()) (err error) {
	locked(func() {
		if err = load(name, v); err == nil {
			f()
			err = save(name, v)
		}
	})
	return err
}

func save(name string, v any) error {
	os.MkdirAll(filepath.Dir(home(name)), 0o700)
	return replace(home(name), v)
}

// replace changes a file in one step, so nobody ever reads half of it.
func replace(file string, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetIndent("", "  ")
	e.SetEscapeHTML(false) // people read these files too
	if err := e.Encode(v); err != nil {
		return err
	}
	t := file + "." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(t, b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(t, file)
}

// locked lets one colony at a time read the usage and choose an account, so tasks started in the same moment spread out.
func locked(f func()) {
	defer turn("lock")()
	f()
}

// turn waits until nobody else holds a lock, and returns what gives it back.
func turn(name string) (done func()) {
	l := hold(name, syscall.LOCK_EX)
	return func() { l.Close() } // which does nothing without a file
}

// hold locks a file until it is closed or this program ends, however it ends. It returns nil when it did not get it.
func hold(name string, how int) *os.File {
	os.MkdirAll(filepath.Dir(home(name)), 0o700)
	f, err := os.OpenFile(home(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), how) != nil {
		f.Close()
		return nil
	}
	return f
}
