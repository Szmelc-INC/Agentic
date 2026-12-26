// Package gpugate is the GPU quiet gate: local GPU work (ollama models, the
// autopilot's local lane) is allowed only while no Steam game runs and
// desktop notifications are not paused (do not disturb = quiet mode for the
// notifications and for the GPU fans), unless an override says otherwise.
//
// One watcher (`agentic gpu-gate watch`, a user service) writes the state to
// $XDG_RUNTIME_DIR/gpu-gate.json every ~2 s; every GPU user reads it, or
// detects the same conditions itself when the file is stale (Current).
package gpugate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// steamClient are process names of the Steam client itself: they may carry a
// SteamAppId without a game running.
var steamClient = map[string]bool{"steam": true, "steamwebhelper": true}

// launchRe is Steam's game launch marker in a command line, as Steam's own
// logs (logs/gameprocess_log.txt, console_log.txt) show it:
//
//	…/ubuntu12_32/reaper SteamLaunch AppId=312520 -- '…/game'
var launchRe = regexp.MustCompile(`(?:^|\s)SteamLaunch\s+AppId=(\d+)`)

// Game is the first running Steam game under proc ("/proc"): a process with
// `SteamLaunch AppId=N` in its command line or SteamAppId=N in its
// environment, N > 0, other than the Steam client. Unreadable processes
// (other users', gone meanwhile) are skipped. ok is false when none runs.
func Game(proc string) (appid string, pid int, ok bool) {
	ents, err := os.ReadDir(proc)
	if err != nil {
		return "", 0, false
	}
	for _, d := range ents {
		n, err := strconv.Atoi(d.Name())
		if err != nil || n <= 0 {
			continue
		}
		dir := filepath.Join(proc, d.Name())
		comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
		if steamClient[strings.TrimSpace(string(comm))] {
			continue
		}
		if cmd, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
			line := string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '}))
			if m := launchRe.FindStringSubmatch(line); m != nil && nonZero(m[1]) {
				return m[1], n, true
			}
		}
		if env, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
			for _, kv := range bytes.Split(env, []byte{0}) {
				if v, found := bytes.CutPrefix(kv, []byte("SteamAppId=")); found && nonZero(string(v)) {
					return string(v), n, true
				}
			}
		}
	}
	return "", 0, false
}

func nonZero(s string) bool {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return err == nil && n > 0
}

// DunstPaused asks dunst whether notifications are paused (`dunstctl
// is-paused`). waybar's custom/notifications button runs `hyperspace notify
// toggle`, which is `dunstctl set-paused toggle`. A dunst that does not answer
// (not running, no session bus) counts as not paused, with the error.
func DunstPaused(ctx context.Context) (bool, error) {
	out, err := exec.CommandContext(ctx, "dunstctl", "is-paused").Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// Probe holds the inputs of one detection; tests swap them.
type Probe struct {
	Proc  string                              // proc root, "/proc"
	Dunst func(context.Context) (bool, error) // DunstPaused
}

// DefaultProbe reads the real system.
func DefaultProbe() Probe { return Probe{Proc: "/proc", Dunst: DunstPaused} }

// Raw is one detection without hysteresis: closed reasons first by weight
// (override, game, dnd). override is "on", "off" or "" (auto).
func (p Probe) Raw(ctx context.Context, override string) (open bool, reason string) {
	switch override {
	case "off":
		return false, ReasonOverride
	case "on":
		return true, ReasonOverride
	}
	if id, _, ok := Game(p.Proc); ok {
		return false, ReasonGame + id
	}
	if p.Dunst != nil {
		if paused, err := p.Dunst(ctx); err == nil && paused {
			return false, ReasonDND
		}
	}
	return true, ""
}

// Reasons in the state file.
const (
	ReasonGame     = "game:" // + Steam app id
	ReasonDND      = "dnd"
	ReasonOverride = "override"
)
