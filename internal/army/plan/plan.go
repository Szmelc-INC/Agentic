// Package plan sizes a bulk job to the workers (compute/ARMY.md §6): measure
// the input, find each worker's scarce unit, pick a pack size, count requests,
// check them against the ledger, and estimate how long the job takes.
package plan

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
)

// Input is the measured job.
type Input struct {
	Items  int     `json:"items"`
	Total  int64   `json:"total_chars"`
	Mean   int     `json:"mean_chars"`
	P50    int     `json:"p50_chars"`
	P90    int     `json:"p90_chars"`
	Max    int     `json:"max_chars"`
	Lang   string  `json:"lang"`
	CPT    float64 `json:"chars_per_token"`
	Tokens int64   `json:"tokens"`
	sizes  []int
}

// MeasureOpts selects what an item is.
type MeasureOpts struct {
	Lines  bool     // every non-empty line of every file is one item (JSONL)
	Exts   []string // only files with these extensions ("" = all text files)
	Hidden bool     // also walk hidden files and directories
}

// Measure walks paths (files or directories) and sizes the items in characters.
func Measure(paths []string, o MeasureOpts) (Input, error) {
	var sizes []int
	add := func(n int) {
		if n > 0 {
			sizes = append(sizes, n)
		}
	}
	extOK := func(p string) bool {
		if len(o.Exts) == 0 {
			return true
		}
		e := strings.TrimPrefix(strings.ToLower(filepath.Ext(p)), ".")
		for _, x := range o.Exts {
			if strings.TrimPrefix(strings.ToLower(x), ".") == e {
				return true
			}
		}
		return false
	}
	file := func(p string) error {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		head := b[:min(len(b), 8192)]
		if bytes.IndexByte(head, 0) >= 0 {
			return nil // binary
		}
		if !o.Lines {
			add(utf8.RuneCount(b))
			return nil
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
		for sc.Scan() {
			add(utf8.RuneCount(bytes.TrimSpace(sc.Bytes())))
		}
		return sc.Err()
	}
	if len(paths) == 0 {
		return Input{}, errors.New("no input: give files or directories")
	}
	for _, root := range paths {
		fi, err := os.Stat(root)
		if err != nil {
			return Input{}, err
		}
		if !fi.IsDir() {
			if err := file(root); err != nil {
				return Input{}, err
			}
			continue
		}
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			hidden := p != root && strings.HasPrefix(d.Name(), ".")
			if d.IsDir() {
				if hidden && !o.Hidden {
					return filepath.SkipDir
				}
				return nil
			}
			if (hidden && !o.Hidden) || !d.Type().IsRegular() || !extOK(p) {
				return nil
			}
			return file(p)
		})
		if err != nil {
			return Input{}, err
		}
	}
	return FromSizes(sizes), nil
}

// FromSizes builds an Input from item sizes in characters.
func FromSizes(sizes []int) Input {
	in := Input{sizes: append([]int(nil), sizes...)}
	sort.Ints(in.sizes)
	in.Items = len(in.sizes)
	for _, s := range in.sizes {
		in.Total += int64(s)
	}
	if in.Items > 0 {
		in.Mean = int(in.Total / int64(in.Items))
		in.P50 = pct(in.sizes, 0.50)
		in.P90 = pct(in.sizes, 0.90)
		in.Max = in.sizes[in.Items-1]
	}
	return in
}

func pct(sorted []int, q float64) int {
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	return sorted[max(0, min(len(sorted)-1, i))]
}

// Opts are the job's shape and the planner's rules.
type Opts struct {
	PromptChars  int           `json:"prompt_chars"`
	AnswerTokens int           `json:"answer_tokens"` // per item
	Levels       int           `json:"levels"`
	Retry        float64       `json:"retry_factor"`
	MaxPack      int           `json:"max_pack"`
	MinQuality   float64       `json:"min_quality"`
	TopShare     float64       `json:"top_share"`
	Private      bool          `json:"private"`
	AllowPaid    bool          `json:"allow_paid"`
	AllowUnknown bool          `json:"allow_unknown"` // plan on workers whose caps or quality are unknown
	Deadline     time.Duration `json:"deadline"`
	Only         []string      `json:"only,omitempty"` // consider only these workers (also untested ones)
	Lang         string        `json:"lang"`
	CPT          float64       `json:"chars_per_token"`
}

// Option is one worker sized to the whole job.
type Option struct {
	Worker    string        `json:"worker"`
	Title     string        `json:"title"`
	Kind      string        `json:"kind"`
	Tier      string        `json:"tier"`
	Quality   float64       `json:"quality"`
	Private   bool          `json:"private"`
	Unit      string        `json:"scarce_unit"`
	Pack      int           `json:"pack"`
	Requests  int64         `json:"requests"`
	ReqTokens int64         `json:"request_tokens"`
	TooBig    int           `json:"too_big"` // items that do not fit one request even alone
	Today     int64         `json:"requests_left_now"`
	PerDay    int64         `json:"requests_per_day"`
	Limited   bool          `json:"limited"`
	Days      int           `json:"extra_days"` // quota days needed beyond what is left now
	Wall      time.Duration `json:"wall"`       // processing time with all lanes busy
	ETA       time.Duration `json:"eta"`
	Feasible  bool          `json:"feasible"`
	Skip      string        `json:"skip,omitempty"`
	Warnings  []string      `json:"warnings,omitempty"`
	items     int
}

// Assignment is part of the recommended plan.
type Assignment struct {
	Role     string        `json:"role"` // strong | mass
	Worker   string        `json:"worker"`
	Items    int           `json:"items"`
	Pack     int           `json:"pack"`
	Requests int64         `json:"requests"`
	ETA      time.Duration `json:"eta"`
	TooBig   int           `json:"too_big,omitempty"`
}

// Check is one preflight item.
type Check struct {
	OK     *bool  `json:"ok"` // nil = do it by hand
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"`
}

// Plan is the planner's answer.
type Plan struct {
	Input     Input        `json:"input"`
	Opts      Opts         `json:"opts"`
	Options   []Option     `json:"options"`
	Recommend []Assignment `json:"recommend"`
	Notes     []string     `json:"notes,omitempty"`
	Preflight []Check      `json:"preflight"`
}

// Make plans the job on every worker of the roster.
func Make(in Input, o Opts, r roster.Roster, st *quota.State, now time.Time, loc *time.Location) Plan {
	if o.Levels < 1 {
		o.Levels = 1
	}
	if o.Retry < 1 {
		o.Retry = 1
	}
	if o.MaxPack < 1 {
		o.MaxPack = 1
	}
	if o.CPT <= 0 {
		o.CPT = 3
	}
	in.Lang, in.CPT = o.Lang, o.CPT
	in.Tokens = int64(float64(in.Total) / o.CPT)
	p := Plan{Input: in, Opts: o}
	for _, w := range r.Workers {
		if len(o.Only) > 0 && !contains(o.Only, w.Name) {
			continue
		}
		p.Options = append(p.Options, size(w, in, in.Items, o, st, now, loc))
	}
	sort.SliceStable(p.Options, func(i, j int) bool {
		a, b := p.Options[i], p.Options[j]
		if (a.Skip == "") != (b.Skip == "") {
			return a.Skip == ""
		}
		if a.Feasible != b.Feasible {
			return a.Feasible
		}
		if a.ETA != b.ETA {
			return a.ETA < b.ETA
		}
		return a.Quality > b.Quality
	})
	p.recommend(r, st, now, loc)
	p.preflight(r)
	return p
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// size estimates one worker doing count items of the job.
func size(w roster.Worker, in Input, count int, o Opts, st *quota.State, now time.Time, loc *time.Location) Option {
	op := Option{Worker: w.Name, Title: w.Title, Kind: w.Kind, Tier: w.Tier, Quality: w.Quality, Private: w.Private, items: count}
	explicit := contains(o.Only, w.Name)
	if ok, why := w.Usable(now, loc); !ok && !(explicit && w.Status == "untested") {
		op.Skip = why
		return op
	}
	switch {
	case w.Tier == "skip" && !explicit:
		op.Skip = "tier skip: " + w.Use
		return op
	case w.Cost == "paid" && !o.AllowPaid:
		op.Skip = "paid: ask the owner first (--paid)"
		return op
	case o.Private && !w.Private:
		op.Skip = "data leaves the machine (--private)"
		return op
	case w.Window <= 0:
		op.Skip = "request window unknown"
		return op
	case w.Latency <= 0:
		op.Skip = "latency unknown" // 0 would win every plan with an ETA of 0
		return op
	case count == 0:
		op.Skip = "no items"
		return op
	}

	limitIn := int64(w.Window)
	op.Unit = "wall-clock"
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			if l.Per == "minute" && l.Unit == "tokens" && l.Value < limitIn {
				limitIn = l.Value
			}
		}
	}
	if w.MaxChars > 0 {
		limitIn = min(limitIn, int64(float64(w.MaxChars)/o.CPT))
	}
	promptTok := int64(float64(o.PromptChars) / o.CPT)
	room := limitIn - promptTok
	if room <= 0 {
		op.Skip = fmt.Sprintf("the prompt alone (%s tok) fills the request limit (%s tok)", roster.Short(promptTok), roster.Short(limitIn))
		return op
	}
	itemTok := max(1, int64(float64(in.P90)/o.CPT))
	pack := int64(o.MaxPack)
	pack = min(pack, room/itemTok)
	if w.Output > 0 {
		pack = min(pack, int64(w.Output/max(1, o.AnswerTokens)))
	}
	if room/itemTok > int64(o.MaxPack) && o.MaxPack < 20 {
		op.Warnings = append(op.Warnings, fmt.Sprintf("pack capped at %d until a bigger one is proven", o.MaxPack))
	}
	pack = max(1, pack)
	op.Pack = int(pack)
	for _, s := range in.sizes {
		if int64(float64(s)/o.CPT) > room {
			op.TooBig++
		}
	}
	if op.TooBig > 0 {
		op.Warnings = append(op.Warnings, fmt.Sprintf("%d item(s) exceed one request (%s tok): split them or send them elsewhere", op.TooBig, roster.Short(room)))
	}
	reqs := int64(math.Ceil(float64(count) / float64(pack)))
	op.Requests = int64(math.Ceil(float64(reqs*int64(o.Levels)) * o.Retry))
	meanTok := int64(float64(in.Mean) / o.CPT)
	op.ReqTokens = promptTok + pack*meanTok
	total := op.ReqTokens + pack*int64(o.AnswerTokens)

	// Speed: latency scaled by request size, paced by per-minute limits, spread over keys.
	spr := w.Latency
	if w.RefTokens > 0 {
		spr *= max(0.3, float64(total)/float64(w.RefTokens))
	}
	perKey := spr / float64(max(1, w.Parallel))
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			if l.Per != "minute" {
				continue
			}
			n := float64(l.Value)
			if l.Unit == "tokens" {
				n = float64(l.Value) / float64(max(1, op.ReqTokens))
				op.Unit = "tokens/minute"
			}
			perKey = max(perKey, 60/n)
		}
	}
	lanes := float64(len(w.Keys))
	op.Wall = time.Duration(float64(op.Requests) * perKey / lanes * float64(time.Second))

	// Quota: what is left now, then whole days.
	op.Today, op.PerDay, op.Limited = st.Remaining(w, op.ReqTokens, now, loc)
	op.ETA = op.Wall
	if op.Limited {
		op.Unit = scarce(w)
		if op.Requests > op.Today {
			if op.PerDay <= 0 {
				op.Skip = "no quota left and none per day"
				return op
			}
			op.Days = int(math.Ceil(float64(op.Requests-op.Today) / float64(op.PerDay)))
			reset := nextReset(w, now, loc)
			op.ETA = max(op.Wall, reset.Sub(now)+time.Duration(op.Days-1)*24*time.Hour+op.Wall/time.Duration(op.Days+1))
		}
	}
	op.Feasible = o.Deadline == 0 || op.ETA <= o.Deadline
	if w.LimitsUnknown {
		op.Warnings = append(op.Warnings, "daily cap unknown: the first daily 429 will say")
	}
	if w.Quality == 0 {
		op.Warnings = append(op.Warnings, "quality unknown: bake-off 5 items first")
	} else if w.Quality < o.MinQuality {
		op.Warnings = append(op.Warnings, fmt.Sprintf("quality %.0f%% below the %.0f%% minimum", 100*w.Quality, 100*o.MinQuality))
	}
	if w.Status == "flaky" {
		op.Warnings = append(op.Warnings, "flaky: expect refusals")
	}
	if w.Status == "untested" {
		op.Warnings = append(op.Warnings, "untested: speed and limits are guesses")
	}
	if len(w.Keys) > 3 && w.Kind == "api" {
		op.Warnings = append(op.Warnings, fmt.Sprintf("%d keys multiply a free quota: likely against the provider's terms", len(w.Keys)))
	}
	return op
}

func scarce(w roster.Worker) string {
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			if l.Per != "minute" {
				return l.Unit + "/" + l.Per
			}
		}
	}
	return "tokens/minute"
}

func nextReset(w roster.Worker, now time.Time, loc *time.Location) time.Time {
	var best time.Time
	for _, b := range w.Buckets {
		for _, l := range b.Limits {
			if l.Per == "minute" {
				continue
			}
			_, end := l.Window(now, loc)
			if best.IsZero() || end.Before(best) {
				best = end
			}
		}
	}
	if best.IsZero() {
		return now.Add(24 * time.Hour)
	}
	return best
}

// good reports whether an option may carry a share of the job on its own.
func (o Option) good(op Opts) bool {
	if o.Skip != "" || !o.Feasible || o.TooBig*20 > max(1, o.items) { // at most 5% must be split first
		return false
	}
	if o.Quality == 0 || hasPrefix(o.Warnings, "daily cap unknown") {
		return op.AllowUnknown
	}
	return o.Quality >= op.MinQuality
}

func hasPrefix(ws []string, p string) bool {
	for _, w := range ws {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

func (p *Plan) recommend(r roster.Roster, st *quota.State, now time.Time, loc *time.Location) {
	n := p.Input.Items
	if n == 0 {
		p.Notes = append(p.Notes, "no items found")
		return
	}
	strongN := 0
	if p.Opts.TopShare > 0 && n >= 10 {
		strongN = int(math.Ceil(float64(n) * p.Opts.TopShare))
	}
	used := ""
	if strongN > 0 {
		var best *Option
		for _, o := range p.Options {
			w, _ := r.Find(o.Worker)
			if o.Tier != "strong" || o.Skip != "" || (o.Quality < p.Opts.MinQuality && !p.Opts.AllowUnknown) {
				continue
			}
			sub := size(w, p.Input, strongN, p.Opts, st, now, loc)
			if !sub.good(p.Opts) {
				continue
			}
			if best == nil || sub.Quality > best.Quality || (sub.Quality == best.Quality && sub.ETA < best.ETA) {
				s := sub
				best = &s
			}
		}
		if best != nil {
			p.Recommend = append(p.Recommend, Assignment{"strong", best.Worker, strongN, best.Pack, best.Requests, best.ETA, 0})
			used = best.Worker
		} else {
			p.Notes = append(p.Notes, fmt.Sprintf("no strong worker has room for the top %d items: everything goes to the mass worker", strongN))
			strongN = 0
		}
	}
	massN := n - strongN
	var best *Option
	for _, o := range p.Options {
		if o.Skip != "" || o.Worker == used || o.Tier == "short" {
			continue
		}
		w, _ := r.Find(o.Worker)
		sub := size(w, p.Input, massN, p.Opts, st, now, loc)
		if !sub.good(p.Opts) {
			continue
		}
		if best == nil || sub.ETA < best.ETA || (sub.ETA == best.ETA && sub.Quality > best.Quality) {
			s := sub
			best = &s
		}
	}
	if best == nil {
		p.Notes = append(p.Notes, "no worker can take the mass within the rules: allow unknown workers (--allow-unknown), extend --deadline, shrink items or pack more")
		return
	}
	p.Recommend = append(p.Recommend, Assignment{"mass", best.Worker, massN, best.Pack, best.Requests, best.ETA, best.TooBig})
	if best.TooBig > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("%d item(s) are bigger than one %s request: split them first (or give them to a worker with a bigger window)", best.TooBig, best.Worker))
	}
	if best.Private {
		p.Notes = append(p.Notes, "the mass stays on this machine")
	}
}

func (p *Plan) preflight(r roster.Roster) {
	yes, no := true, false
	ok := func(b bool) *bool {
		if b {
			return &yes
		}
		return &no
	}
	room, fits := true, true
	var detail []string
	for _, a := range p.Recommend {
		for _, o := range p.Options {
			if o.Worker != a.Worker {
				continue
			}
			w, _ := r.Find(o.Worker)
			if o.Limited && a.Requests > o.Today {
				room = false
				detail = append(detail, fmt.Sprintf("%s needs %d requests, %d left now (%d/day)", a.Worker, a.Requests, o.Today, o.PerDay))
			}
			if o.TooBig > 0 {
				fits = false
			}
			_ = w
		}
	}
	p.Preflight = append(p.Preflight,
		Check{ok(room), "ledger has room for every planned request now", strings.Join(detail, "; ")},
		Check{ok(fits), "largest request fits the per-minute limit and window of its worker", ""},
		Check{&yes, "model names mapped to buckets, aliases removed", "the roster maps them; `army show WORKER`"},
		Check{nil, "local: `ollama ps`, one warm-up call, model fits in VRAM (~27 GB free)", "`army preflight` checks that Ollama answers"},
		Check{nil, "output header records worker, exact model and time", ""},
		Check{nil, "keys verified through free metadata", "Gemini models.list · OpenRouter /api/v1/key · Cohere check-api-key"},
		Check{nil, "bake-off: 5 varied items per candidate, then a 5-item tracer through all levels", ""},
	)
}

// Dur formats a duration short: 45s, 12m, 3h20m, 2d4h.
func Dur(d time.Duration) string {
	switch {
	case d <= 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()+0.5))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) - 60*h
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	days := int(d.Hours()) / 24
	return fmt.Sprintf("%dd%dh", days, int(d.Hours())-24*days)
}
