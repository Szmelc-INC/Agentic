package autopilot

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Escalation reports why a Bash command run by a worker would gain root,
// directly (sudo, pkexec, doas, su, run0) or through a tool that asks for it
// (pacman/yay/paru installs, makepkg -s/-i/-r, system systemctl/systemd-run,
// szmelc install & co.). "" means the command looks harmless. The command is
// parsed as a shell script, so chains (&&, ||, ;, |), $( ), backticks,
// subshells, env prefixes, full paths, wrappers (env, nohup, timeout, xargs,
// …), `bash -c` and eval are all seen. Dry-run forms pass (szmelc -n,
// pacman -p, makepkg without -s/-i/-r). It can't see inside scripts or
// Makefiles: a tripwire for a cooperative worker, not a sandbox.
func Escalation(cmd string) string {
	return escalation(cmd, 0)
}

const guardDepth = 8 // nesting of bash -c / eval / heredocs

// guardFallback finds an escalating command at a command start when the
// script doesn't parse: an unparsable command must not slip through.
var guardFallback = regexp.MustCompile(`(^|[;&|(\x60\n]|\$\()\s*(\S*/)?(sudo|pkexec|doas|su|run0)(\s|$)`)

func escalation(cmd string, depth int) string {
	if depth > guardDepth {
		return "too deeply nested shell"
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		if m := guardFallback.FindStringSubmatch(cmd); m != nil {
			return "`" + m[3] + "` runs as root"
		}
		return ""
	}
	why := ""
	syntax.Walk(f, func(n syntax.Node) bool {
		if why != "" {
			return false
		}
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		if c, ok := st.Cmd.(*syntax.CallExpr); ok {
			args := words(c.Args)
			if why = callEscalation(args, depth); why == "" && isShell(args) {
				for _, r := range st.Redirs { // bash <<EOF … EOF runs the body
					if r.Hdoc != nil {
						why = escalation(wordText(r.Hdoc), depth+1)
					}
				}
			}
		}
		return why == "" // Walk still visits $( ), backticks and nested statements
	})
	return why
}

// words turns call arguments into strings; quotes are removed, anything
// dynamic ($x, $(…)) becomes "\x00" so it can never match a rule.
func words(ws []*syntax.Word) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = wordText(w)
	}
	return out
}

func wordText(w *syntax.Word) string {
	var b strings.Builder
	var part func(p syntax.WordPart, quoted bool)
	part = func(p syntax.WordPart, quoted bool) {
		switch p := p.(type) {
		case *syntax.Lit:
			if quoted {
				b.WriteString(p.Value)
			} else {
				b.WriteString(unescape.Replace(p.Value)) // \sudo runs sudo
			}
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				part(q, true)
			}
		default:
			b.WriteByte(0)
		}
	}
	for _, p := range w.Parts {
		part(p, false)
	}
	return b.String()
}

// unescape removes the backslashes of an unquoted word.
var unescape = strings.NewReplacer(`\\`, `\`, `\`, "")

var shells = []string{"sh", "bash", "zsh", "dash", "ksh", "mksh", "fish"}

func isShell(args []string) bool {
	return len(args) > 0 && slices.Contains(shells, path.Base(args[0]))
}

// skipOpts drops leading options (and the values of those in withArg) and a
// "--" terminator.
func skipOpts(args []string, withArg ...string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		a := args[0]
		args = args[1:]
		if a == "--" {
			break
		}
		if slices.Contains(withArg, a) && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

func callEscalation(args []string, depth int) string {
	for len(args) > 0 {
		name, rest := path.Base(args[0]), args[1:]
		switch name {
		case "sudo", "pkexec", "doas", "su", "run0", "sudoedit":
			return "`" + name + "` runs as root"
		case "reboot", "poweroff", "shutdown", "halt":
			return "`" + name + "` stops the machine"
		case "env":
		envOpts:
			for len(rest) > 0 {
				a := rest[0]
				switch {
				case a == "-S" || a == "--split-string":
					return escalation(strings.Join(rest[1:], " "), depth+1)
				case strings.HasPrefix(a, "--split-string="):
					return escalation(strings.TrimPrefix(a, "--split-string=")+" "+strings.Join(rest[1:], " "), depth+1)
				case a == "-u" || a == "-C" || a == "--unset" || a == "--chdir":
					rest = rest[min(2, len(rest)):]
				case a == "--":
					rest = rest[1:]
					break envOpts
				case strings.HasPrefix(a, "-") || strings.Contains(a, "="):
					rest = rest[1:] // options and NAME=value
				default:
					break envOpts
				}
			}
			args = rest
		case "command":
			for _, a := range rest {
				if !strings.HasPrefix(a, "-") {
					break
				}
				if strings.ContainsAny(a, "vV") {
					return "" // command -v sudo only looks it up
				}
			}
			args = skipOpts(rest)
		case "exec":
			args = skipOpts(rest, "-a")
		case "nohup", "time", "builtin", "setsid", "chronic", "unbuffer", "caffeinate", "systemd-inhibit":
			args = skipOpts(rest, "--what", "--who", "--why", "--mode")
		case "nice":
			args = skipOpts(rest, "-n", "--adjustment")
		case "ionice":
			args = skipOpts(rest, "-c", "-n", "-p", "-P", "-u", "--class", "--classdata")
		case "stdbuf":
			args = skipOpts(rest, "-i", "-o", "-e")
		case "timeout":
			args = skipOpts(rest, "-k", "-s", "--kill-after", "--signal")
			if len(args) > 0 {
				args = args[1:] // the duration
			}
		case "watch":
			args = skipOpts(rest, "-n", "--interval", "-q", "--equexit")
		case "xargs":
			args = skipOpts(rest, "-I", "-n", "-P", "-d", "-L", "-s", "-a", "-E",
				"--max-args", "--max-procs", "--delimiter", "--max-lines", "--max-chars", "--arg-file")
		case "eval":
			return escalation(strings.Join(rest, " "), depth+1)
		case "find":
			for i, a := range rest { // find … -exec CMD … \; runs CMD
				if a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" {
					cmd := rest[i+1:]
					if j := slices.IndexFunc(cmd, func(w string) bool { return w == ";" || w == "+" }); j >= 0 {
						cmd = cmd[:j]
					}
					if why := callEscalation(cmd, depth+1); why != "" {
						return why
					}
				}
			}
			return ""
		default:
			if slices.Contains(shells, name) {
				for i, a := range rest {
					if a == "-c" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c")) {
						if i+1 < len(rest) {
							return escalation(rest[i+1], depth+1)
						}
					}
				}
				return ""
			}
			return toolEscalation(name, rest)
		}
	}
	return ""
}

// flags collects the short option letters and long options of args (up to
// "--"), and the positional arguments.
func flags(args []string) (short string, long, pos []string) {
	for i, a := range args {
		switch {
		case a == "--":
			return short, long, append(pos, args[i+1:]...)
		case strings.HasPrefix(a, "--"):
			long = append(long, strings.SplitN(a[2:], "=", 2)[0])
		case strings.HasPrefix(a, "-") && a != "-":
			short += a[1:]
		default:
			pos = append(pos, a)
		}
	}
	return
}

func has(short string, long []string, s string, l ...string) bool {
	if strings.ContainsAny(short, s) {
		return true
	}
	for _, x := range l {
		if slices.Contains(long, x) {
			return true
		}
	}
	return false
}

// pacOp is the operation of a pacman-style command line (S, U, R, Q, …).
func pacOp(short string, long []string) byte {
	for _, c := range []byte(short) {
		if c >= 'A' && c <= 'Z' {
			return c
		}
	}
	for l, op := range map[string]byte{"sync": 'S', "upgrade": 'U', "remove": 'R', "database": 'D',
		"query": 'Q', "files": 'F', "deptest": 'T', "version": 'V', "getpkgbuild": 'G', "show": 'P',
		"yay": 'Y', "build": 'B', "web": 'W'} {
		if slices.Contains(long, l) {
			return op
		}
	}
	return 0
}

// pacmanEscalation: which pacman operations change the system (need root).
func pacmanEscalation(name string, op byte, short string, long []string) string {
	print := has(short, long, "p", "print")
	no := "`" + name + " -" + string(op) + "` changes installed packages (needs root)"
	switch op {
	case 'S':
		switch {
		case has(short, long, "yc", "refresh", "clean"):
			return no // -Sy refreshes, -Sc cleans the cache: both as root
		case print || has(short, long, "silg", "search", "info", "list", "groups"):
			return "" // -Sp, -Ss, -Si, -Sl, -Sg only look
		}
		return no
	case 'U', 'R':
		if print {
			return ""
		}
		return no
	case 'D':
		if has(short, long, "k", "check") {
			return ""
		}
		return no
	case 'F':
		if has(short, long, "y", "refresh") {
			return no
		}
	}
	return ""
}

func toolEscalation(name string, rest []string) string {
	short, long, pos := flags(rest)
	help := has(short, long, "h", "help")
	switch name {
	case "pacman":
		if help {
			return ""
		}
		return pacmanEscalation(name, pacOp(short, long), short, long)
	case "yay", "paru":
		if help {
			return ""
		}
		switch op := pacOp(short, long); op {
		case 0:
			if len(pos) > 0 {
				return "`" + name + " TERM` installs packages (needs root)"
			}
			return "`" + name + "` alone upgrades the system (needs root)"
		case 'Y':
			if has(short, long, "c", "clean") {
				return "`" + name + " -Yc` removes packages (needs root)"
			}
		case 'B':
			return "`" + name + " -B` builds and installs (needs root)"
		default:
			return pacmanEscalation(name, op, short, long)
		}
	case "makepkg":
		if has(short, long, "isr", "install", "syncdeps", "rmdeps") {
			return "`makepkg -s/-i/-r` calls pacman as root; build with plain `makepkg` (or in a container)"
		}
	case "systemctl", "systemd-run":
		if slices.Contains(long, "user") || help {
			return ""
		}
		if name == "systemctl" && systemctlReadOnly(rest) {
			return ""
		}
		return "`" + name + "` without --user acts on system units (needs root)"
	case "szmelc":
		if help || has(short, long, "n", "dry-run") || len(pos) == 0 {
			return ""
		}
		verb, sub := pos[0], ""
		if len(pos) > 1 {
			sub = pos[1]
		}
		switch {
		case slices.Contains([]string{"install", "reinstall", "fix", "uninstall", "remove", "rm",
			"update", "upgrade", "on", "off", "toggle"}, verb),
			(verb == "repo" || verb == "remote") && slices.Contains([]string{"add", "remove", "rm"}, sub),
			(verb == "daemons" || verb == "services") && slices.Contains([]string{"start", "stop", "restart", "enable", "disable"}, sub):
			v := verb
			if slices.Contains([]string{"repo", "remote", "daemons", "services"}, verb) {
				v += " " + sub
			}
			return "`szmelc " + v + "` changes installed software, as root (or over the live szmelc with -u); use `szmelc " + v + " --dry-run`"
		}
	}
	return ""
}

// systemctlReadOnly: verbs that only look at system units.
func systemctlReadOnly(rest []string) bool {
	_, _, pos := flags(skipValues(rest, "-t", "-p", "-P", "-H", "-M", "-n", "-o", "-s",
		"--type", "--property", "--host", "--machine", "--lines", "--output", "--signal", "--state"))
	if len(pos) == 0 {
		return true // list-units
	}
	v := pos[0]
	return strings.HasPrefix(v, "list-") || strings.HasPrefix(v, "is-") ||
		slices.Contains([]string{"status", "show", "cat", "help", "get-default", "show-environment"}, v)
}

// skipValues drops the separate values of the given options anywhere in args.
func skipValues(args []string, withArg ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		out = append(out, args[i])
		if slices.Contains(withArg, args[i]) {
			i++
		}
	}
	return out
}
