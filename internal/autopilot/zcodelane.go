package autopilot

// Provider lanes of kind "zcode" (T-0349): a queue task with a `repo:` line runs
// as one agent turn of the ZCode CLI (GLM coding plan) in a fresh worktree and
// ends in a draft PR that Claude verifies. The lane keeps the contract of the
// router lanes (tags, guard, stop/start, failed = off the lane at once), with
// two differences: the meter is the plan's credit estimate (provider/zai, read
// from ZCode's log) and the pass has its own unit.
//
// Trust: the model gets file tools only, inside a sandbox whose one writable
// tree is the worktree (zcode.SandboxArgv). The engine commits, pushes and
// opens the PR; it refuses a diff that touches .github or adds a nested .git.
// It never merges.
//
// Auth: auth_cmd prints the key. It is empty by default and the lane then
// holds; the lane never mints or looks up a key by itself.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/provider"
	"github.com/Szmelc-INC/Agentic/internal/provider/zai"
	"github.com/Szmelc-INC/Agentic/internal/zcode"
)

// KindZcode is the provider lane kind that runs the ZCode agent.
const KindZcode = "zcode"

// The model may read and edit files, nothing else: no shell, no web, no helpers.
var (
	zcodeAllow = []string{"Read", "Glob", "Grep", "Edit", "Write", "TodoWrite"}
	zcodeDeny  = []string{"Bash", "WebFetch", "WebSearch", "Agent", "Task", "Skill", "NotebookEdit"}
)

// ZcodeAPI is what a zcode lane needs from outside.
type ZcodeAPI interface {
	Key(ctx context.Context, r Router) (string, error) // the model key of auth_cmd
	Status(ctx context.Context) (provider.Status, error)
	Run(ctx context.Context, r Router, o zcode.RunOptions) (*zcode.Result, error)
}

// CLIZcode is the ZcodeAPI over the real CLI, sandboxed.
type CLIZcode struct{}

// Key implements ZcodeAPI. The output never reaches an error or a log.
func (CLIZcode) Key(ctx context.Context, r Router) (string, error) {
	b, err := run(ctx, nil, r.AuthCmd[0], r.AuthCmd[1:]...)
	if err != nil {
		return "", errors.New("auth_cmd failed")
	}
	if k := strings.TrimSpace(string(b)); k != "" {
		return k, nil
	}
	return "", errors.New("auth_cmd printed nothing")
}

// Status implements ZcodeAPI.
func (CLIZcode) Status(ctx context.Context) (provider.Status, error) { return zai.New().Probe(ctx) }

// Run implements ZcodeAPI.
func (CLIZcode) Run(ctx context.Context, r Router, o zcode.RunOptions) (*zcode.Result, error) {
	argv, err := zcode.SandboxArgv(ctx, r.Cmd, o.Workspace)
	if err != nil {
		return nil, err
	}
	var ss *zcode.Session
	var res *zcode.Result
	err = zcode.WithArgv(ctx, argv, o.Workspace, func(c *zcode.Conn) { ss = zcode.NewSession(c, o) }, func(*zcode.Conn) error {
		var rerr error
		res, rerr = ss.Run(ctx)
		return rerr
	})
	return res, err
}

func (r Router) checkKind() error {
	switch {
	case r.Kind == "":
		return nil
	case r.Kind != KindZcode:
		return fmt.Errorf("autopilot config: provider_lanes %s: kind %q (want empty or %s)", r.Name, r.Kind, KindZcode)
	case !strings.HasPrefix(r.Model, zai.Account+"/"):
		return fmt.Errorf("autopilot config: provider_lanes %s: model must be %s/…: the meter sees no other account", r.Name, zai.Account)
	}
	return nil
}

// zcodeUsage is the plan's reading as a meter row. Unknown usage is not zero
// usage: any window without a number makes the status not ok, so the guard holds.
func (e *Engine) zcodeUsage(ctx context.Context, r Router) (RouterUsage, error) {
	if e.Zcode == nil {
		return RouterUsage{}, errors.New("no zcode runner")
	}
	if len(r.AuthCmd) == 0 {
		return RouterUsage{}, errors.New("no GLM auth (auth_cmd is empty)")
	}
	st, err := e.Zcode.Status(ctx)
	if err != nil {
		return RouterUsage{}, err
	}
	row := ProviderUsage{Name: r.Provider, Status: st.State, Limits: map[string]float64{}, Remaining: map[string]float64{},
		Today: Counts{Requests: e.zcodeToday(r)}}
	if st.State == provider.StateLean { // near a limit: hold decides
		row.Status = "ok"
	}
	for _, w := range st.Windows {
		if w.Used < 0 {
			row.Status = "unknown usage (" + cmp.Or(st.Summary, w.Name) + ")"
			continue
		}
		row.Limits[w.Name], row.Remaining[w.Name] = 1, 1-w.Used
	}
	if len(st.Windows) == 0 {
		row.Status = "unknown usage"
	}
	return RouterUsage{Providers: []ProviderUsage{row}}, nil
}

// zcodeToday is the number of runs lane r started today (the state file "DATE N").
func (e *Engine) zcodeToday(r Router) int {
	day, n, _ := strings.Cut(e.St.Get(r.key("today")), " ")
	if day != e.St.Now().Format(time.DateOnly) {
		return 0
	}
	c, _ := strconv.Atoi(n)
	return c
}

// lockLane takes lane r's run lock (one agent run at a time).
func (e *Engine) lockLane(r Router) (func(), error) {
	release, ok, err := e.St.lock(r.key("lock"), false)
	if err == nil && !ok {
		err = fmt.Errorf("%s lane: a run is active", r.ID())
	}
	return release, err
}

// RouterRunNow is RouterRun for a manual run: an agent lane takes its lock first.
func (e *Engine) RouterRunNow(ctx context.Context, r Router, t Task) (string, error) {
	if r.Kind == KindZcode {
		if err := e.St.Init(); err != nil {
			return "", err
		}
		release, err := e.lockLane(r)
		if err != nil {
			return "", err
		}
		defer release()
	}
	return e.RouterRun(ctx, r, t)
}

// AgentTick is one pass of the zcode lane r (`autopilot router tick --lane NAME`, in its own unit).
func (e *Engine) AgentTick(ctx context.Context, r Router) error {
	if r.Kind != KindZcode {
		return fmt.Errorf("%s is no zcode lane: it runs in the common pass (router tick)", r.ID())
	}
	if err := e.St.Init(); err != nil {
		return err
	}
	if !r.Enabled || e.St.Has("stopped") {
		return nil
	}
	release, err := e.lockLane(r)
	if err != nil {
		return nil // another pass runs
	}
	defer release()
	tasks, err := e.Tasks.List(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks { // we hold the lock, so a claimed task is what a dead run left
		if t.Kind == "task" && t.Status == "doing" && t.Assignee == r.Assignee {
			e.routerFail(ctx, r, t, errors.New("the run died (its worktree is kept)"))
		}
	}
	e.laneRouterTick(ctx, r, e.Cfg.rank(tasks, e.St.scores(), false, r.lane()))
	return nil
}

// zcodeRun runs t (show = its full text) on lane r and returns the PR's URL.
func (e *Engine) zcodeRun(ctx context.Context, r Router, t Task, show string) (string, error) {
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=doing", "assignee=" + r.Assignee}, r.ID()+" lane: started on "+r.Model)
	_ = e.St.Put(r.key("today"), fmt.Sprintf("%s %d", e.St.Now().Format(time.DateOnly), e.zcodeToday(r)+1))
	url, dir, err := e.zcodeDo(ctx, r, t, show)
	if err != nil {
		if dir != "" {
			err = fmt.Errorf("%w (worktree: %s)", err, dir)
		}
		e.routerFail(ctx, r, t, err)
		return "", err
	}
	_ = e.St.Put(r.key("last"), t.ID+" "+r.Model+" "+url)
	e.St.Log("%s done %s via %s → %s", r.ID(), t.ID, r.Model, url)
	_ = e.Tasks.Log(ctx, t.ID, fmt.Sprintf("%s done: draft PR %s — worktree: %s", r.ID(), url, dir))
	_ = e.Tasks.Set(ctx, t.ID, []string{"status=todo", "assignee=", "tags=" + strings.Join(routerRetag(r, t.Tags, TagVerify, TagVerifyDiff, TagRouterDone), ",")},
		r.ID()+" done → Claude verifies the draft PR (nothing was built or tested)")
	return url, nil
}

func (e *Engine) zcodeDo(ctx context.Context, r Router, t Task, show string) (url, dir string, err error) {
	body, repo := taskBody(show)
	if repo == "" {
		return "", "", errors.New("the task has no `repo:` line")
	}
	if e.Zcode == nil || len(r.AuthCmd) == 0 {
		return "", "", errors.New("no GLM auth (auth_cmd is empty)")
	}
	key, err := e.Zcode.Key(ctx, r)
	if err != nil {
		return "", "", err
	}
	stamp := e.St.Now().Unix()
	ws := Workspace{Repo: expand(repo), Branch: fmt.Sprintf("%s/%s-%d", r.Name, t.ID, stamp),
		Dir: filepath.Join(filepath.Dir(r.OutDir), "wt", fmt.Sprintf("%s-%d", t.ID, stamp))}
	if err := (CLIWrapi{}).Prepare(ctx, ws); err != nil {
		return "", "", err
	}
	base, err := git(ctx, ws.Dir, "rev-parse", "HEAD")
	if err != nil {
		return "", ws.Dir, err
	}
	d, _ := time.ParseDuration(r.Timeout)
	h := home() // no private paths to an outside provider
	prompt := fmt.Sprintf("Do this task in the git repository in the current directory. Edit the files directly; you can read, "+
		"search and edit files, but not run commands, build or browse. Make the smallest complete change, follow the style of "+
		"the code around it, and do not touch .git or .github. Others commit your work. End with a short summary of what you "+
		"changed and what still has to be tested.\n\nTask %s: %s\n\n%s", t.ID, strings.ReplaceAll(t.Title, h, "~"), strings.ReplaceAll(body, h, "~"))
	model, err := zcode.ParseModel(r.Model)
	if err != nil {
		return "", ws.Dir, err
	}
	res, err := e.Zcode.Run(ctx, r, zcode.RunOptions{Workspace: ws.Dir, Mode: "guarded", Model: model, Prompt: prompt, Timeout: d,
		AllowTools: zcodeAllow, DenyTools: zcodeDeny, APIKey: key})
	if err != nil {
		return "", ws.Dir, errors.New(strings.ReplaceAll(err.Error(), key, "***"))
	}
	if res == nil || !res.OK {
		return "", ws.Dir, errors.New("the run did not succeed")
	}
	url, err = e.zcodePR(ctx, r, t, ws, base, strings.ReplaceAll(res.Response, key, "***"))
	return url, ws.Dir, err
}

// zcodePR commits what the run left in the worktree and opens the draft PR.
func (e *Engine) zcodePR(ctx context.Context, r Router, t Task, ws Workspace, base, answer string) (string, error) {
	if err := noNestedGit(ws.Dir); err != nil {
		return "", err
	}
	if _, err := git(ctx, ws.Dir, "add", "-A"); err != nil {
		return "", err
	}
	names, err := git(ctx, ws.Dir, "diff", "--cached", "--name-only", "--no-renames", "-z", base)
	if err != nil {
		return "", err
	}
	files := strings.FieldsFunc(names, func(c rune) bool { return c == 0 })
	if len(files) == 0 {
		return "", errors.New("the run changed nothing")
	}
	if i := slices.IndexFunc(files, func(f string) bool { return strings.HasPrefix(strings.ToLower(f), ".github/") }); i >= 0 {
		return "", fmt.Errorf("the diff touches %s: not pushed", files[i])
	}
	title := fmt.Sprintf("%s: %s", t.ID, clip(strings.Join(strings.Fields(t.Title), " "), 80))
	if _, err := git(ctx, ws.Dir, "commit", "-q", "--no-verify", "-m", title+" [skip ci]", "-m", "Written by "+r.Model+" (agentic autopilot, "+r.ID()+" lane)."); err != nil {
		return "", err
	}
	if _, err := git(ctx, ws.Dir, "push", "-q", "--no-verify", "-u", "origin", ws.Branch); err != nil {
		return "", err
	}
	// The model's words go in a fence: an @name or a link in them stays text.
	fence := "```"
	for strings.Contains(answer, fence) {
		fence += "`"
	}
	text := fmt.Sprintf("Draft by `%s` (agentic autopilot, %s lane) for %s. Nothing was built or tested; review every line before merging.\n\n"+
		"The model's summary (untrusted):\n\n%stext\n%s\n%s\n", r.Model, r.ID(), t.ID, fence, clip(answer, 4000), fence)
	out, err := runDir(ctx, ws.Dir, strings.NewReader(text), "gh", "pr", "create", "--draft", "--base", "main", "--head", ws.Branch, "--title", title, "--body-file", "-")
	if err != nil {
		return "", fmt.Errorf("branch %s is pushed, but: %w", ws.Branch, err)
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		return "", fmt.Errorf("branch %s is pushed, but gh printed no PR URL", ws.Branch)
	}
	return lines[len(lines)-1], nil
}

// noNestedGit refuses a repository inside the worktree: git would read its config, which can name commands to run.
func noNestedGit(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(d.Name(), ".git") && filepath.Dir(p) != dir {
			return fmt.Errorf("the run left a nested %s: not committed", strings.TrimPrefix(p, dir+"/"))
		}
		return nil
	})
}

// git runs git in dir without hooks.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	b, err := runDir(ctx, dir, nil, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)...)
	return strings.TrimSpace(string(b)), err
}
