package main

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const launchd = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>colony-lend</string>
<key>ProgramArguments</key><array><string>/usr/bin/env</string>%s</array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>StandardOutPath</key><string>%[2]s</string><key>StandardErrorPath</key><string>%[2]s</string>
</dict></plist>
`

const systemd = `[Service]
ExecStart=/usr/bin/env%s
Restart=always
RestartSec=30
[Install]
WantedBy=default.target
`

// service is what starts "colony lend" with this computer: a file, and the commands that turn it on and off.
func service() (file, text, on, off string) {
	u, _ := os.UserHomeDir()
	self, _ := os.Executable()
	args := ""
	for _, a := range []string{"PATH=" + os.Getenv("PATH"), "COLONY_DIR=" + home(), self, "lend"} {
		if runtime.GOOS == "darwin" {
			args += "<string>" + html.EscapeString(a) + "</string>"
		} else {
			args += ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(a) + `"`
		}
	}
	if runtime.GOOS == "darwin" {
		file, me := filepath.Join(u, "Library", "LaunchAgents", "colony-lend.plist"), fmt.Sprintf("gui/%d", os.Getuid())
		return file, fmt.Sprintf(launchd, args, html.EscapeString(home("lend.log"))),
			"launchctl bootstrap " + me + " " + quote(file), "launchctl bootout " + me + "/colony-lend"
	}
	// Without linger it starts when the person signs in, which is fine too.
	return filepath.Join(u, ".config", "systemd", "user", "colony-lend.service"), fmt.Sprintf(systemd, args),
		"systemctl --user daemon-reload && systemctl --user enable --now colony-lend && { loginctl --no-ask-password enable-linger || true; }",
		"systemctl --user disable --now colony-lend"
}

func autostart() error {
	if runtime.GOOS != "darwin" && exec.Command("systemctl", "--user", "show-environment").Run() != nil {
		return fmt.Errorf("systemd does not run here, so start `colony lend` the way this computer starts its programs. In WSL, `systemd=true` under `[boot]` in /etc/wsl.conf turns it on")
	}
	file, text, on, _ := service()
	os.MkdirAll(filepath.Dir(file), 0o700)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		return err
	}
	_, err := sh(on)
	return err
}

// lendNoMore ends what lend began: the start by itself, and this computer's name in the projects.
func lendNoMore() error {
	if file, _, _, off := service(); there(file) {
		sh(off)
		os.Remove(file)
	}
	c := config()
	for _, l := range c.Lends {
		if err := push(l.Dir, "origin", ":"+helpers+c.Me); err != nil {
			fmt.Println(err)
		}
	}
	fmt.Println("This computer does no more tasks for others. What it has of the projects stays in " + home("projects") + ".")
	return settings(func(c *Config) { c.Lends = nil })
}
