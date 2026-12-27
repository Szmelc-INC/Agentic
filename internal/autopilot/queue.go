package autopilot

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Score is the ranker's judgement of one task, 1..5 each.
type Score struct {
	V  int   `json:"V"` // end-to-end value
	I  int   `json:"I"` // interface/contract stability it locks in
	C  int   `json:"C"` // context and time cost
	R  int   `json:"R"` // rework risk
	At int64 `json:"scored"`
}

// Item is a queued task with its rank: score = U·V·I / (C·R), where U (1..5)
// is 1 + the number of open tasks depending on it.
type Item struct {
	Task
	U int `json:"U"`
	Score
	Rank float64 `json:"score"`
	Tier int     `json:"tier"` // 0 = has a top tag
}

var taskID = regexp.MustCompile(`^[A-Z]-[0-9]+$`)

// scores reads scores.tsv; the last line of a task wins, broken lines are skipped.
func (s State) scores() map[string]Score {
	out := map[string]Score{}
	b, _ := os.ReadFile(s.path("scores.tsv"))
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) < 6 {
			continue
		}
		var n [5]int64
		bad := false
		for i := range n {
			v, err := strconv.ParseInt(f[i+1], 10, 64)
			n[i], bad = v, bad || err != nil
		}
		if !bad {
			out[f[0]] = Score{V: int(n[0]), I: int(n[1]), C: int(n[2]), R: int(n[3]), At: n[4]}
		}
	}
	return out
}

// SetScore stores one score in scores.tsv.
func (s State) SetScore(id string, v Score, why string) error {
	if !taskID.MatchString(id) {
		return fmt.Errorf("bad task id %q (want e.g. T-0042)", id)
	}
	for _, n := range []int{v.V, v.I, v.C, v.R} {
		if n < 1 || n > 5 {
			return errors.New("V I C R must be 1-5")
		}
	}
	release, _, err := s.lock("scores.lock", true)
	if err != nil {
		return err
	}
	defer release()
	b, err := os.ReadFile(s.path("scores.tsv"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err // never replace scores that could not be read
	}
	var out strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && !strings.HasPrefix(l, id+"\t") {
			out.WriteString(l + "\n")
		}
	}
	why = strings.NewReplacer("\t", " ", "\n", " ").Replace(why)
	fmt.Fprintf(&out, "%s\t%d\t%d\t%d\t%d\t%d\t%s", id, v.V, v.I, v.C, v.R, s.Now().Unix(), why)
	if err := s.Put("scores.tsv", out.String()); err != nil {
		return err
	}
	s.Log("score %s V%d I%d C%d R%d %s", id, v.V, v.I, v.C, v.R, why)
	return nil
}

// Rank builds the Claude queue: tagged tasks that can run now, best first,
// without the WrAPI lane's (LaneQueue). Order:
// resumed (doing) → top tier → rank → prio → source order. all also keeps
// tasks whose deps are still open.
func (c Config) Rank(tasks []Task, scores map[string]Score, all bool) []Item {
	return c.rank(tasks, scores, all, LaneClaude)
}

// LaneQueue is the WrAPI lane's queue: queue tasks the lane takes (see
// Wrapi.takes), deps done, in the same order. Rank leaves them out.
func (c Config) LaneQueue(tasks []Task, scores map[string]Score) []Item {
	return c.rank(tasks, scores, false, LaneWrapi)
}

// LocalQueue is the local lane's queue (see Local.takes), same order. Its
// tasks wait while the GPU gate is closed: they never fall back to Claude.
// RouterQueue is the router lane's queue.
func (c Config) RouterQueue(tasks []Task, scores map[string]Score) []Item {
	return c.rank(tasks, scores, false, LaneRouter)
}

func (c Config) LocalQueue(tasks []Task, scores map[string]Score) []Item {
	return c.rank(tasks, scores, false, LaneLocal)
}

// Lanes a queue task can run on.
const (
	LaneClaude = ""
	LaneWrapi  = "wrapi"
	LaneLocal  = "local"
)

// LaneOf is the lane of a queue task: the local lane's tags win over the
// WrAPI lane's (a private task never reaches WrAPI, see Wrapi.takes).
func (c Config) LaneOf(t Task) string {
	switch {
	case c.Local.takes(t):
		return LaneLocal
	case c.Router.takes(t):
		return LaneRouter
	case slices.ContainsFunc(c.Providers, func(r Router) bool { return r.takes(t) }):
		i := slices.IndexFunc(c.Providers, func(r Router) bool { return r.takes(t) })
		return c.Providers[i].lane()
	case c.Wrapi.takes(t):
		return LaneWrapi
	}
	return LaneClaude
}

func (c Config) rank(tasks []Task, scores map[string]Score, all bool, lane string) []Item {
	done, wanted := map[string]bool{}, map[string]int{}
	for _, t := range tasks {
		if t.Status == "done" || (t.Kind == "q" && t.Status == "answered") {
			done[t.ID] = true
		}
		if t.Status != "done" && t.Status != "dropped" {
			for _, d := range t.Deps {
				wanted[d]++
			}
		}
	}
	var out []Item
	for _, t := range tasks {
		open := t.Status == "todo" || t.Status == "inbox" || (t.Status == "doing" && t.Assignee == c.Assignee)
		if t.Kind != "task" || !open || !slices.Contains(t.Tags, c.Tag) || c.LaneOf(t) != lane {
			continue
		}
		if !all && slices.ContainsFunc(t.Deps, func(d string) bool { return !done[d] }) {
			continue
		}
		it := Item{Task: t, U: min(1+wanted[t.ID], 5), Tier: 1}
		if s, ok := scores[t.ID]; ok {
			it.Score = s
		} else {
			d := prioValue(t.Prio)
			it.Score = Score{V: d, I: d, C: 3, R: 3}
		}
		if slices.ContainsFunc(t.Tags, func(g string) bool { return slices.Contains(c.TopTags, g) }) {
			it.Tier = 0
		}
		it.Rank = math.Round(float64(it.U*it.V*it.I)/float64(max(it.C*it.R, 1))*100) / 100
		out = append(out, it)
	}
	resumed := func(i Item) int {
		if i.Status == "doing" {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b Item) int {
		return cmp.Or(cmp.Compare(resumed(a), resumed(b)), cmp.Compare(a.Tier, b.Tier),
			cmp.Compare(b.Rank, a.Rank), cmp.Compare(a.Prio, b.Prio))
	})
	return out
}

func prioValue(p string) int {
	switch p {
	case "P0":
		return 4
	case "P1":
		return 3
	case "P3":
		return 1
	}
	return 2
}

// unblock is one blocked task whose questions are all answered.
type unblock struct {
	id        string
	deps      []string // left after dropping the questions
	questions []string
}

func (c Config) answered(tasks []Task) []unblock {
	ans := map[string]bool{}
	for _, t := range tasks {
		if t.Kind == "q" && t.Status == "answered" {
			ans[t.ID] = true
		}
	}
	var out []unblock
	for _, t := range tasks {
		if t.Kind != "task" || t.Status != "blocked" || !slices.Contains(t.Tags, c.Tag) {
			continue
		}
		u, ok := unblock{id: t.ID}, true
		for _, d := range t.Deps {
			if strings.HasPrefix(d, "Q-") {
				u.questions = append(u.questions, d)
				ok = ok && ans[d]
			} else {
				u.deps = append(u.deps, d)
			}
		}
		if ok && len(u.questions) > 0 {
			out = append(out, u)
		}
	}
	return out
}

// NotQueued says, for every task of the listing that no queue takes, why
// (blocked, doing by someone else, no tag, open deps …). It mirrors rank's
// filter: a task is in some lane's queue exactly when it has no entry here.
func (c Config) NotQueued(tasks []Task) map[string]string {
	done := map[string]bool{}
	for _, t := range tasks {
		if t.Status == "done" || (t.Kind == "q" && t.Status == "answered") {
			done[t.ID] = true
		}
	}
	out := map[string]string{}
	for _, t := range tasks {
		if t.Kind != "task" {
			continue
		}
		var open []string
		for _, d := range t.Deps {
			if !done[d] {
				open = append(open, d)
			}
		}
		why := ""
		switch {
		case t.Status == "done" || t.Status == "dropped":
			why = t.Status
		case t.Status == "blocked":
			why = "blocked"
			if len(open) > 0 {
				why += ", waits for " + strings.Join(open, ", ")
			}
		case t.Status == "doing" && t.Assignee != c.Assignee:
			why = "doing by " + cmp.Or(t.Assignee, "nobody")
		case t.Status != "todo" && t.Status != "inbox" && t.Status != "doing":
			why = "status " + t.Status
		case !slices.Contains(t.Tags, c.Tag):
			why = "no " + c.Tag + " tag"
		case len(open) > 0:
			why = "waits for " + strings.Join(open, ", ")
		}
		if why != "" {
			out[t.ID] = why
		}
	}
	return out
}
