package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	"github.com/Szmelc-INC/Agentic/internal/army/ui"
)

// The views `army tui` shares with the ARMY tab of `agentic tui`.

// RosterView draws the worker list next to the selected worker's card in w×h
// cells. sel and scroll (of the card) are clamped in place; cards caches the
// rendered cards.
func RosterView(s ui.Styles, ws []roster.Worker, sel, scroll *int, cards map[string]string, now time.Time, loc *time.Location, w, h int) string {
	if len(ws) == 0 {
		return s.Dim.Render("  empty roster")
	}
	*sel = max(0, min(*sel, len(ws)-1))
	listW := 26
	for _, wk := range ws {
		listW = max(listW, lipgloss.Width(wk.Name)+10)
	}
	listW = min(listW, max(20, w/3))
	// list, windowed around the selection
	start := max(0, min(*sel-h/2, len(ws)-h))
	var list []string
	for i := start; i < min(len(ws), start+h); i++ {
		wk := ws[i]
		mark := "  "
		name := s.Silver.Render(wk.Name)
		if ok, _ := wk.Usable(now, loc); !ok || wk.Tier == "skip" {
			name = s.Dim.Render(wk.Name)
		}
		if i == *sel {
			mark = s.Accent.Render("▌ ")
			name = s.Bold.Render(wk.Name)
		}
		tier := s.Dim.Render(wk.Tier)
		if wk.Tier == "strong" {
			tier = s.Accent.Render(wk.Tier)
		}
		row := mark + name
		gap := max(1, listW-lipgloss.Width(row)-lipgloss.Width(tier)-1)
		list = append(list, row+strings.Repeat(" ", gap)+tier)
	}
	left := lipgloss.NewStyle().Width(listW).Render(strings.Join(list, "\n"))
	sep := s.Line.Render(strings.Repeat("│\n", max(1, h-1)) + "│")

	lines := strings.Split(card(s, ws[*sel], max(20, w-listW-4), cards), "\n")
	*scroll = max(0, min(*scroll, len(lines)-h))
	right := strings.Join(lines[*scroll:min(len(lines), *scroll+h)], "\n")
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", sep, " ", right)
}

func card(s ui.Styles, w roster.Worker, width int, cards map[string]string) string {
	key := fmt.Sprintf("%s@%d", w.Name, width)
	if c, ok := cards[key]; ok {
		return c
	}
	md := WorkerMarkdown(w)
	out := md
	if txt, err := RenderMarkdown(md, s.C, width-2); err == nil {
		out = strings.Trim(txt, "\n")
	}
	cards[key] = out
	return out
}

// EventsView is the table of the newest 200 quota ledger events, newest first.
func EventsView(s ui.Styles, evs []quota.Event, loc *time.Location, w int) string {
	if len(evs) == 0 {
		return s.Dim.Render("no ledger events yet: scripts write them with `army take` / `army mark`")
	}
	if len(evs) > 200 {
		evs = evs[len(evs)-200:]
	}
	var rows [][]string
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		spent := ""
		if ev.Requests > 0 {
			spent = fmt.Sprintf("%d req", ev.Requests)
		}
		if ev.Tokens > 0 {
			spent += " " + roster.Short(ev.Tokens) + " tok"
		}
		op := ev.Op
		switch op {
		case "take":
			op = s.Accent.Render(op)
		case "deny", "mark":
			op = s.Danger.Render(op)
		default:
			op = s.Silver.Render(op)
		}
		rows = append(rows, []string{ev.Time.In(loc).Format("01-02 15:04:05"), op, ev.Worker, ev.Key, ev.Bucket, strings.TrimSpace(spent),
			s.Dim.Render(trunc(ev.Reason, max(10, w-80)))})
	}
	return s.Header.Render("events") + s.Dim.Render("  newest first") + "\n\n" +
		s.Table([]string{"time", "op", "worker", "key", "bucket", "spent", "reason"}, rows, nil)
}
