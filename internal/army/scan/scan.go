// Package scan is the deep discovery behind `agentic army scan` and the Scan
// view of the ARMY tab: it walks whole disks for AI tools, harness configs,
// models, session stores and API keys (names only, never values).
//
// Safety rules:
//   - nothing is walked before the caller got consent for a Plan (MakePlan
//     only reads the mount table, filesystem totals and the last results);
//   - read-only: directories are listed; the only files ever opened are Ollama
//     manifests (sizes) and env/shell files (variable names); credential files
//     are reported by path and never opened;
//   - symlinks are never followed, other mounts are never entered;
//   - the walk runs on one thread with nice 19 and idle I/O priority.
package scan

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

// Item kinds, in display order.
const (
	KindTool    = "tool"    // an AI executable or AppImage
	KindHarness = "harness" // an agent harness config directory or file
	KindModel   = "model"
	KindSession = "session" // a session store; Count = sessions in it
	KindKey     = "key"     // a variable name or credential file, never a value
)

// Kinds lists the item kinds in display order.
var Kinds = []string{KindTool, KindHarness, KindModel, KindSession, KindKey}

// MaxItems bounds the items kept per root.
const MaxItems = 50000

// Item is one finding.
type Item struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size,omitempty"`
	Count int    `json:"count,omitempty"` // sessions, or files of a sharded model
	Note  string `json:"note,omitempty"`
}

// RootResult is one completely walked root.
type RootResult struct {
	Path     string         `json:"path"`
	Mount    bool           `json:"mount"`
	On       string         `json:"on,omitempty"` // the mount point that holds Path
	At       time.Time      `json:"at"`           // when the walk ended
	Seconds  float64        `json:"seconds"`
	Entries  int64          `json:"entries"`
	Denied   int64          `json:"denied,omitempty"`  // directories and files that could not be read
	Skipped  map[string]int `json:"skipped,omitempty"` // pruned directories by reason
	Dropped  int            `json:"dropped,omitempty"` // items beyond MaxItems
	Priority string         `json:"priority,omitempty"`
	Items    []Item         `json:"items"`
}

// Progress is updated by a running scan and may be read from any goroutine.
type Progress struct {
	Entries, Found, Denied atomic.Int64
	Root                   atomic.Int64 // index of the root being walked
	dir                    atomic.Pointer[string]
}

// Dir is the directory being listed.
func (p *Progress) Dir() string {
	if s := p.dir.Load(); s != nil {
		return *s
	}
	return ""
}

// Run walks the roots of plan one after another and hands every completed one
// to done (nil = ignore). It returns ctx.Err() when cancelled: the root under
// way is thrown away, so done only ever sees full results.
func Run(ctx context.Context, plan Plan, p *Progress, done func(RootResult) error) error {
	if p == nil {
		p = &Progress{}
	}
	errc := make(chan error, 1)
	go func() {
		// Priorities are per thread on Linux and nice cannot be raised back:
		// the goroutine keeps its thread, which dies with it.
		runtime.LockOSThread()
		prio := lowerPriority()
		errc <- run(ctx, plan, p, prio, done)
	}()
	return <-errc
}

func run(ctx context.Context, plan Plan, p *Progress, prio string, done func(RootResult) error) error {
	for i, r := range plan.Roots {
		p.Root.Store(int64(i))
		w := newWalker(ctx, plan, r.Path, p)
		start := time.Now()
		if err := w.walk(r.Path, scope{}); err != nil {
			return err
		}
		w.res.At = time.Now()
		w.res.Seconds = w.res.At.Sub(start).Seconds()
		w.res.Mount, w.res.On, w.res.Priority = r.Mount, r.On, prio
		if done != nil {
			if err := done(w.res); err != nil {
				return err
			}
		}
	}
	return nil
}

type fileID struct{ dev, ino uint64 }

func idOf(fi os.FileInfo) (fileID, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}, false
	}
	return fileID{uint64(st.Dev), uint64(st.Ino)}, true //nolint:unconvert // types differ per OS
}

type walker struct {
	ctx    context.Context
	root   string
	stops  map[string]bool // mount points other than root
	ids    map[fileID]bool // the plan's mounts and roots, by identity
	p      *Progress
	res    RootResult
	shards map[string]int // sharded model → index in res.Items
}

func newWalker(ctx context.Context, plan Plan, root string, p *Progress) *walker {
	w := &walker{ctx: ctx, root: root, stops: map[string]bool{}, ids: map[fileID]bool{}, p: p,
		res: RootResult{Path: root, Skipped: map[string]int{}, Items: []Item{}}, shards: map[string]int{}}
	for _, m := range plan.mountPoints {
		w.stops[m] = true
	}
	for _, list := range [][]Root{plan.known, plan.Roots} {
		for _, r := range list {
			if fi, err := os.Stat(r.Path); err == nil {
				if id, ok := idOf(fi); ok {
					w.ids[id] = true
				}
			}
		}
	}
	return w
}

func (w *walker) add(it Item) int {
	if len(w.res.Items) >= MaxItems {
		w.res.Dropped++
		return -1
	}
	w.res.Items = append(w.res.Items, it)
	w.p.Found.Add(1)
	return len(w.res.Items) - 1
}

func (w *walker) denied() { w.res.Denied++; w.p.Denied.Add(1) }

// skipDirs are never entered: no AI data of interest, private key stores, or
// copies of what is walked elsewhere.
var skipDirs = map[string]string{
	"node_modules": "packages", "__pycache__": "packages", ".git": "git internals",
	".ssh": "private keys", ".gnupg": "private keys", ".password-store": "private keys",
	".snapshots": "snapshots", "timeshift": "snapshots", "timeshift-btrfs": "snapshots",
	"lost+found": "system",
}

// skipPaths are container stores: layers of images, not this system.
var skipPaths = []string{"/var/lib/docker", "/var/lib/containerd", "/var/lib/containers", "/.local/share/containers/storage"}

func skipReason(path, name string) string {
	if r := skipDirs[name]; r != "" {
		return r
	}
	for _, s := range skipPaths {
		if strings.HasSuffix(path, s) {
			return "container layers"
		}
	}
	return ""
}

// walk lists dir and recurses. The only error is the context's.
func (w *walker) walk(dir string, sc scope) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.p.dir.Store(&dir)
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		w.denied()
		return nil
	}
	if fi, err := f.Stat(); err == nil && dir != w.root {
		if id, ok := idOf(fi); ok {
			if w.ids[id] {
				// a root or mount of its own, maybe under another path (a
				// btrfs subvolume below the mounted top level)
				f.Close()
				w.res.Skipped["separate roots"]++
				return nil
			}
		}
	}
	sc = w.enter(dir, sc)
	var subs []string
	for {
		ents, err := f.ReadDir(512)
		for _, e := range ents {
			w.res.Entries++
			w.p.Entries.Add(1)
			name := e.Name()
			path := filepath.Join(dir, name)
			if !e.IsDir() {
				w.file(path, name, e, sc)
				continue
			}
			switch why := skipReason(path, name); {
			case w.stops[path]:
				w.res.Skipped["other mounts"]++
			case why != "":
				w.res.Skipped[why]++
			default:
				subs = append(subs, name)
			}
		}
		if err != nil || len(ents) == 0 {
			break // io.EOF, or a directory that went away
		}
		if err := w.ctx.Err(); err != nil {
			f.Close()
			return err
		}
	}
	f.Close()
	for _, s := range subs {
		if err := w.walk(filepath.Join(dir, s), sc); err != nil {
			return err
		}
	}
	return nil
}

// Clean makes a file name safe to print: control, bidi and other
// non-printing characters become "·".
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return '·'
		}
		return r
	}, s)
}
