package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const launchdLabel = "com.ghostbytestudios.spndr"

type serviceUnit struct {
	kind string
	file string
	body string
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func renderLaunchd(entry, home string) string {
	log := xmlEscaper.Replace(filepath.Join(home, "daemon.log"))
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>start</string>
    <string>--foreground</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>SPNDR_HOME</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchdLabel, xmlEscaper.Replace(entry), xmlEscaper.Replace(home), log, log)
}

func renderSystemd(entry, home string) string {
	return fmt.Sprintf(`[Unit]
Description=Spndr local API proxy
After=default.target

[Service]
Type=simple
ExecStart=%s start --foreground
Environment=%s
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`, systemdQuote(entry), systemdQuote("SPNDR_HOME="+home))
}

var systemdPlain = regexp.MustCompile(`^[A-Za-z0-9_./:=-]+$`)

func systemdQuote(value string) string {
	if systemdPlain.MatchString(value) {
		return value
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(value) + `"`
}

func planService(home string) (serviceUnit, error) {
	entry, err := entryPath()
	if err != nil {
		return serviceUnit{}, err
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return serviceUnit{}, err
	}
	dir := os.Getenv("SPNDR_SERVICE_DIR")
	switch runtime.GOOS {
	case "darwin":
		if dir == "" {
			dir = filepath.Join(user, "Library", "LaunchAgents")
		}
		return serviceUnit{kind: "launchd", file: filepath.Join(dir, launchdLabel+".plist"), body: renderLaunchd(entry, home)}, nil
	case "linux":
		if dir == "" {
			config := os.Getenv("XDG_CONFIG_HOME")
			if config == "" {
				config = filepath.Join(user, ".config")
			}
			dir = filepath.Join(config, "systemd", "user")
		}
		return serviceUnit{kind: "systemd", file: filepath.Join(dir, "spndr.service"), body: renderSystemd(entry, home)}, nil
	}
	return serviceUnit{}, core.Errorf("unsupported_platform",
		"spndr service install supports per-user launchd on macOS and systemd --user on Linux.")
}

func dryRun() bool { return os.Getenv("SPNDR_SERVICE_DRY_RUN") == "1" }

type installReply struct {
	OK     bool   `json:"ok"`
	File   string `json:"file"`
	Loaded bool   `json:"loaded"`
	Detail string `json:"detail"`
}

func installService(home string) (installReply, error) {
	unit, err := planService(home)
	if err != nil {
		return installReply{}, err
	}
	if err := os.MkdirAll(filepath.Dir(unit.file), 0o700); err != nil {
		return installReply{}, err
	}
	if err := os.WriteFile(unit.file, []byte(unit.body), 0o600); err != nil {
		return installReply{}, err
	}
	reply := installReply{OK: true, File: unit.file, Detail: "Wrote the unit file and skipped loading it."}
	if dryRun() {
		return reply, nil
	}
	if unit.kind == "systemd" {
		reload, reloaded := runQuiet("systemctl", "--user", "daemon-reload")
		enable, enabled := runQuiet("systemctl", "--user", "enable", "--now", "spndr.service")
		reply.Loaded, reply.Detail = enabled, "Enabled the systemd user service."
		if !enabled {
			if reloaded {
				reload = ""
			}
			reply.Detail = strings.TrimSpace(reload + " " + enable)
		}
		return reply, nil
	}
	reply.Detail, reply.Loaded = runQuiet("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), unit.file)
	return reply, nil
}

func stopPlan(unit serviceUnit) []string {
	if unit.kind == "systemd" {
		return []string{"systemctl", "--user", "stop", "spndr.service"}
	}
	return []string{"launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), unit.file}
}

type unitStop struct {
	installed bool
	ok        bool
	detail    string
}

func stopInstalledUnit(home string) (unitStop, error) {
	unit, err := planService(home)
	if core.CodeOf(err) == "unsupported_platform" {
		return unitStop{}, nil
	}
	if err != nil {
		return unitStop{}, err
	}
	if _, err := os.Stat(unit.file); err != nil {
		return unitStop{}, nil
	}
	plan := stopPlan(unit)
	if dryRun() {
		return unitStop{installed: true, ok: true, detail: "dry-run: " + strings.Join(plan, " ")}, nil
	}
	detail, ok := runQuiet(plan[0], plan[1:]...)
	return unitStop{installed: true, ok: ok, detail: detail}, nil
}

type uninstallReply struct {
	OK      bool   `json:"ok"`
	Removed bool   `json:"removed"`
	File    string `json:"file"`
	Detail  string `json:"detail"`
}

func uninstallService(home string) (uninstallReply, error) {
	unit, err := planService(home)
	if err != nil {
		return uninstallReply{}, err
	}
	reply := uninstallReply{OK: true, File: unit.file, Detail: "Removed the unit file."}
	if !dryRun() {
		if unit.kind == "systemd" {
			reply.Detail, _ = runQuiet("systemctl", "--user", "disable", "--now", "spndr.service")
		} else {
			reply.Detail, _ = runQuiet("launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), unit.file)
		}
	}
	switch err := os.Remove(unit.file); {
	case err == nil:
		reply.Removed = true
	case !errors.Is(err, os.ErrNotExist):
		return uninstallReply{}, err
	}
	return reply, nil
}

func runQuiet(name string, args ...string) (string, bool) {
	raw, err := exec.Command(name, args...).CombinedOutput()
	output := strings.TrimSpace(string(raw))
	if err == nil {
		if output == "" {
			output = "ok"
		}
		return output, true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strings.TrimSpace(fmt.Sprintf("failed: %s exited %d. %s", name, exit.ExitCode(), output)), false
	}
	return "failed: could not run " + name, false
}
