package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// own is what people make for themselves in the folder of an account, says code.claude.com/docs/en/claude-directory. The
// rest there belongs to the account or to the work done with it. Plugins need no copy: settings.json names them, and
// Claude Code then fetches them itself.
var own = []string{"settings.json", "CLAUDE.md", "keybindings.json", "skills", "agents", "commands", "rules", "output-styles", "themes", "workflows"}

var (
	secretFile = regexp.MustCompile(`^\.|\.(pem|key|p12)$|^id_(rsa|ed25519|ecdsa)$`)
	secretKey  = regexp.MustCompile(`^(env|.*Helper|aws.*|gcp.*|forceLogin.*|inferenceIdp.*|attributionProject|remote)$`) // or tied to the account
	secretText = regexp.MustCompile(`sk-[\w-]{16}|gh[a-z]_\w{16}|github_pat_\w{16}|xox[a-z]-[\w-]{10}|A[KS]IA[0-9A-Z]{16}|eyJ[\w-]{16}|(?i:bearer|basic) +[\w.+/=-]{16}`)
)

// share gives an account the settings of another one and says in a line what it copied and what it left out. What the account
// has already stays as it is.
func share(from, to Login) string {
	var copied, left []string
	for _, name := range own {
		root, _ := filepath.EvalSymlinks(filepath.Join(from.folder(), name))
		some := false
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			in, _ := filepath.Rel(root, p)
			at, skip := filepath.Join(to.folder(), name, in), error(nil)
			if d.IsDir() {
				skip = fs.SkipDir
			}
			switch {
			case in == "synced" || in == ".trash": // Claude Code gets these from the account itself
				return skip
			case in != "." && secretFile.MatchString(d.Name()):
				left = append(left, filepath.Join(name, in))
				return skip
			case there(at) && in == "." && d.IsDir():
				return nil
			case there(at):
				return skip
			case d.IsDir():
				return os.MkdirAll(at, 0o700)
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil // it points nowhere
			}
			if some = true; d.Type()&fs.ModeSymlink != 0 {
				return os.Symlink(real, at)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if name != "settings.json" {
				i, err := d.Info()
				if err != nil {
					return err
				}
				return os.WriteFile(at, b, i.Mode().Perm())
			}
			all := map[string]any{}
			text := json.NewDecoder(bytes.NewReader(b))
			text.UseNumber() // so that no number changes on the way through
			if err := text.Decode(&all); err != nil {
				return err
			}
			left = append(left, without(all, name+": ")...)
			return replace(at, all)
		})
		if err != nil && !os.IsNotExist(err) {
			left = append(left, name+" ("+err.Error()+")")
		} else if some {
			copied = append(copied, name)
		}
	}
	s := "Nothing to copy from " + from.Name + "."
	if len(copied) > 0 {
		s = "Copied from " + from.Name + ": " + strings.Join(copied, ", ") + "."
	}
	if len(left) > 0 {
		slices.Sort(left)
		s += " Left out, as it may be secret or belong to the account: " + strings.Join(left, ", ") + "."
	}
	return s
}

// without takes out of settings what may be secret, and returns the names of that.
func without(all map[string]any, path string) (left []string) {
	secret := func(v any) bool { b, _ := json.Marshal(v); return secretText.Match(b) }
	for k, v := range all {
		if in, ok := v.(map[string]any); ok && !secretKey.MatchString(k) {
			left = append(left, without(in, path+k+".")...)
		} else if list, ok := v.([]any); ok && !secretKey.MatchString(k) {
			if clean := slices.DeleteFunc(slices.Clone(list), secret); len(clean) < len(list) {
				all[k], left = clean, append(left, path+k)
			}
		} else if secretKey.MatchString(k) || secret(v) {
			delete(all, k)
			left = append(left, path+k)
		}
	}
	return left
}
