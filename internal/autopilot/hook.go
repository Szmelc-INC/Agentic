package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// HookPre is the PreToolUse hook of a worker. deny is set when a Bash
// command would escalate privileges (see Escalation); it is checked on every
// call, hold or not. hold is set during a budget hold, when only checkpoint
// commands pass; input it can't parse is refused then. "" = allowed. This
// keeps a well-meaning worker inside its limits; it is not a security
// boundary.
func (e *Engine) HookPre(worker string, in io.Reader) (deny, hold string) {
	if worker == "" {
		return "", ""
	}
	var call struct {
		Tool  string `json:"tool_name"`
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	bash := json.NewDecoder(in).Decode(&call) == nil && call.Tool == "Bash"
	if bash {
		if why := Escalation(call.Input.Command); why != "" {
			return "ESCALATION GUARD: " + why + ". Autopilot workers never gain root, not even through a tool: " +
				"smoke-test with the tool's dry-run (szmelc --dry-run, pacman -p) or in a container/VM. " +
				"Don't route around this; if the task needs root, ask the owner (sz add q) and block the task.", ""
		}
	}
	if !e.St.Has("hold") || (bash && e.holdAllowed().MatchString(call.Input.Command)) {
		return "", ""
	}
	return "", fmt.Sprintf("BUDGET HOLD: 5h/7d limit almost used. Checkpoint now (git commit+push WIP, sz log %s \"HOLD checkpoint → next step\"), "+
		"then end your answer. Only %s commands are allowed.", worker, strings.Join(e.allowed(), "/"))
}

func (e *Engine) allowed() []string {
	out := append([]string(nil), e.Cfg.HoldAllow...)
	if !slices.Contains(out, e.Cfg.Self) {
		out = append(out, e.Cfg.Self)
	}
	return out
}

func (e *Engine) holdAllowed() *regexp.Regexp {
	var alt []string
	for _, a := range e.allowed() {
		alt = append(alt, strings.Join(strings.Fields(regexp.QuoteMeta(a)), `[ \t]+`))
	}
	return regexp.MustCompile(`(?m)^[ \t]*(cd [^;|&\n]*&&[ \t]*)?(` + strings.Join(alt, "|") + `)(\s|$)`)
}

// HookEvent handles every other hook of a worker (Stop): log and kick a tick.
func (e *Engine) HookEvent(ctx context.Context, worker, event string) error {
	if worker == "" {
		return nil
	}
	e.St.Log("hook %s %s", event, worker)
	return e.Units.Kick(ctx)
}
