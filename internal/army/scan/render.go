package scan

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

// Promise says what a scan does; every consent question shows it.
var Promise = []string{
	"Read-only: lists every directory below, follows no links, sends nothing anywhere.",
	"Opens only env/shell files (key names, never values) and Ollama manifests.",
	"One thread, nice 19, idle I/O; can be stopped at any time. Results stay in a private cache.",
}

// Duration formats an estimate or a run time.
func Duration(d time.Duration) string {
	switch {
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

// Bytes formats a size in binary units.
func Bytes(n int64) string {
	if n <= 0 {
		return "-"
	}
	f, u := float64(n), 0
	for f >= 1024 && u < 5 {
		f, u = f/1024, u+1
	}
	if u == 0 || f >= 100 {
		return fmt.Sprintf("%.0f %s", f, []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}[u])
	}
	return fmt.Sprintf("%.1f %s", f, []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}[u])
}

// ETAText sums a plan up: "about 12m00s".
func (p Plan) ETAText() string {
	sum, unknown := p.ETA()
	switch {
	case unknown == len(p.Roots):
		return "unknown time"
	case unknown > 0:
		return fmt.Sprintf("about %s, plus %d of unknown size", Duration(sum), unknown)
	}
	return "about " + Duration(sum)
}

// Row is one root of a plan: disk type, used space, estimate and its basis.
func (r Root) Row() []string {
	eta := "?"
	if r.ETA > 0 {
		eta = "~" + Duration(r.ETA)
	}
	disk := strings.TrimSpace(r.FS + " " + r.Disk)
	if disk == "" {
		disk = "-"
	}
	return []string{Clean(r.Path), disk, Bytes(r.Used), eta, r.Basis}
}

// RowHead names the columns of Row.
var RowHead = []string{"PATH", "DISK", "USED", "TIME", "ESTIMATED FROM"}

// Text renders a plan for the CLI.
func (p Plan) Text(s ui.Styles) string {
	rows := [][]string{}
	for _, r := range p.Roots {
		rows = append(rows, r.Row())
	}
	return s.Table(RowHead, rows, map[int]bool{2: true, 3: true}) + "\n" + strings.Join(Promise, "\n") + "\n"
}

var kindTitle = map[string]string{KindTool: "AI tools", KindHarness: "Harness configs", KindModel: "Models",
	KindSession: "Session stores", KindKey: "Keys (names only)"}

// perKind is how many rows a section shows unless all is set.
const perKind = 10

// Text renders the cached results: tools, harnesses and keys grouped by name,
// or one row per path with all. match filters items (nil = everything).
func (c Cache) Text(s ui.Styles, all bool, match func(Item) bool) string {
	if len(c.Roots) == 0 {
		return s.Dim.Render("no scan results yet") + "\n"
	}
	var b strings.Builder
	items := c.Items()
	for _, kind := range Kinds {
		var l []Item
		for _, it := range items[kind] {
			if match == nil || match(it) {
				l = append(l, it)
			}
		}
		rows, head, right := table(kind, l, all)
		fmt.Fprintf(&b, "%s %s\n", s.Header.Render(kindTitle[kind]), s.Dim.Render(fmt.Sprintf("(%d)", len(l))))
		if len(rows) == 0 {
			b.WriteString(s.Dim.Render("  none") + "\n\n")
			continue
		}
		more := 0
		if !all && len(rows) > perKind {
			more, rows = len(rows)-perKind, rows[:perKind]
		}
		b.WriteString(s.Table(head, rows, right))
		if more > 0 {
			b.WriteString(s.Dim.Render(fmt.Sprintf("  %d more: --all", more)) + "\n")
		}
		if kind == KindKey {
			b.WriteString(s.Dim.Render("  limits of a provider: agentic army limits -p NAME") + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(s.Header.Render("Scanned") + "\n")
	var rows [][]string
	for _, r := range c.List() {
		var skipped []string
		for why, n := range r.Skipped {
			skipped = append(skipped, fmt.Sprintf("%s %d", why, n))
		}
		sort.Strings(skipped)
		if r.Dropped > 0 {
			skipped = append(skipped, fmt.Sprintf("%d findings over the limit", r.Dropped))
		}
		rows = append(rows, []string{Clean(r.Path), r.At.Local().Format("2006-01-02 15:04"),
			Duration(time.Duration(r.Seconds * float64(time.Second))), fmt.Sprint(r.Entries), fmt.Sprint(r.Denied), strings.Join(skipped, ", ")})
	}
	b.WriteString(s.Table([]string{"PATH", "WHEN", "TOOK", "ENTRIES", "UNREADABLE", "SKIPPED DIRS"}, rows, map[int]bool{2: true, 3: true, 4: true}))
	return b.String()
}

func table(kind string, l []Item, all bool) (rows [][]string, head []string, right map[int]bool) {
	switch kind {
	case KindModel:
		for _, it := range l {
			rows = append(rows, []string{Clean(it.Name), Bytes(it.Size), Clean(it.Path)})
		}
		return rows, []string{"MODEL", "SIZE", "PATH"}, map[int]bool{1: true}
	case KindSession:
		for _, it := range l {
			rows = append(rows, []string{it.Name, fmt.Sprint(it.Count), Clean(it.Path)})
		}
		return rows, []string{"HARNESS", "SESSIONS", "PATH"}, map[int]bool{1: true}
	}
	if all {
		for _, it := range l {
			note := it.Note
			if note == "" {
				note = "-"
			}
			rows = append(rows, []string{Clean(it.Name), note, Clean(it.Path)})
		}
		return rows, []string{"NAME", "NOTE", "PATH"}, nil
	}
	at := map[string]int{}
	n := map[string]int{}
	for _, it := range l { // sorted by name, so the first path is stable
		if _, ok := at[it.Name]; !ok {
			at[it.Name] = len(rows)
			rows = append(rows, []string{Clean(it.Name), "", Clean(it.Path)})
		}
		n[it.Name]++
		rows[at[it.Name]][1] = fmt.Sprint(n[it.Name])
	}
	return rows, []string{"NAME", "PLACES", "FIRST PATH"}, map[int]bool{1: true}
}
