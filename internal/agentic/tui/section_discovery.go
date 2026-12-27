package tui

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/Agentic/internal/agentic/state"
	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	"github.com/Szmelc-INC/Agentic/internal/harness"
	"github.com/Szmelc-INC/Agentic/internal/provider"
	"github.com/Szmelc-INC/Agentic/internal/session"
)

func init() {
	RegisterSection(4, func() Section { return &discoverySection{harnesses: findHarnesses, drivers: wrapiDrivers} })
}

const discoveryTitle = "Discovery"

// discoverySection is F4: what this machine has: harnesses (like `agentic
// harness detect`), providers and local models (from the Report), WrAPI
// drivers ranked (`wrapi drivers --rank`, through the autopilot's client)
// and the repos and sessions the Report found.
type discoverySection struct {
	env       Env
	harnesses func() ([]foundHarness, error)
	drivers   func(context.Context) ([]autopilot.WrapiDriver, error)
	d         *discoveryData
	loading   bool
	filter    string
}

type foundHarness struct {
	Name, Bin, Path string // Path: where Bin is on PATH ("" = not found)
	Detected        bool
}

type discoveryData struct {
	Harnesses []foundHarness
	HarnErr   string
	Drivers   []autopilot.WrapiDriver
	DrvErr    string
}

type discoveryMsg struct{ d discoveryData }

func (discoveryMsg) ScreenTitle() string { return discoveryTitle }

func (s *discoverySection) Configure(e Env)        { s.env = e }
func (s *discoverySection) Title() string          { return discoveryTitle }
func (s *discoverySection) SetFilter(f string)     { s.filter = f }
func (s *discoverySection) Refresh() time.Duration { return time.Minute }
func (s *discoverySection) Keys() []Key            { return []Key{{"r", "re-scan"}, {"/", "filter"}} }

func findHarnesses() ([]foundHarness, error) {
	home, err := harness.Home()
	if err != nil {
		return nil, err
	}
	var out []foundHarness
	for _, n := range harness.Names() {
		h, _ := harness.Get(n)
		row := foundHarness{Name: n, Bin: h.Bin, Detected: h.Detect != nil && h.Detect(home)}
		if h.Bin != "" {
			row.Path, _ = exec.LookPath(h.Bin)
		}
		out = append(out, row)
	}
	return out, nil
}

// wrapiDrivers asks the WrAPI CLI the autopilot is configured with (default
// `wrapi`); a machine without it has no drivers, not an error.
func wrapiDrivers(ctx context.Context) ([]autopilot.WrapiDriver, error) {
	cmd := "wrapi"
	if cfg, err := autopilot.LoadConfig(autopilot.ConfigPath()); err == nil && cfg.Wrapi.Cmd != "" {
		cmd = cfg.Wrapi.Cmd
	}
	if _, err := exec.LookPath(cmd); err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return autopilot.CLIWrapi{Cmd: cmd}.Drivers(ctx)
}

func (s *discoverySection) load() tea.Cmd {
	if s.loading {
		return nil
	}
	s.loading = true
	hf, df := s.harnesses, s.drivers
	return func() tea.Msg {
		var d discoveryData
		var err error
		if d.Harnesses, err = hf(); err != nil {
			d.HarnErr = err.Error()
		}
		if d.Drivers, err = df(context.Background()); err != nil {
			d.DrvErr = err.Error()
		}
		return discoveryMsg{d}
	}
}

func (s *discoverySection) Update(msg tea.Msg, _ *state.Report) (Section, tea.Cmd) {
	switch msg := msg.(type) {
	case RefreshMsg:
		return s, s.load()
	case discoveryMsg:
		s.loading, s.d = false, &msg.d
	}
	return s, nil
}

func strs(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		return anyStrings(x)
	}
	return nil
}

func (s *discoverySection) View(r *state.Report, w, h int) string {
	st := s.env.St
	var b strings.Builder
	head := func(t string, n int) {
		fmt.Fprintf(&b, "%s %s\n", st.Header.Render(t), st.Dim.Render(fmt.Sprintf("(%d)", n)))
	}
	if s.d == nil {
		b.WriteString(st.Dim.Render("scanning…") + "\n")
	} else {
		var rows [][]string
		for _, hr := range s.d.Harnesses {
			if !contains(s.filter, hr.Name, hr.Bin) {
				continue
			}
			found := st.Dim.Render("-")
			if hr.Detected {
				found = st.Accent.Render("detected")
			}
			rows = append(rows, []string{providerStyle(st, hr.Name).Render(hr.Name), found, orDash(hr.Bin), orDash(hr.Path)})
		}
		head("Harnesses", len(rows))
		b.WriteString(st.Table([]string{"HARNESS", "CONFIG", "BIN", "ON PATH"}, rows, nil))
		if s.d.HarnErr != "" {
			b.WriteString(st.Danger.Render("  "+s.d.HarnErr) + "\n")
		}
		// a long tail shares one line per exclusion reason ("not in the pool": dozens)
		var drv []string
		grouped, order := map[string][]string{}, []string{}
		n := 0
		for i, d := range s.d.Drivers {
			if !contains(s.filter, d.Site) {
				continue
			}
			n++
			if d.Excluded != "" && len(drv) >= 8 || d.Excluded == "not in the pool" {
				if grouped[d.Excluded] == nil {
					order = append(order, d.Excluded)
				}
				grouped[d.Excluded] = append(grouped[d.Excluded], d.Site)
				continue
			}
			line := fmt.Sprintf("%2d. %-18s %6.2f", i+1, d.Site, d.Score)
			switch {
			case d.Excluded != "":
				line = st.Dim.Render(line + "  excluded: " + d.Excluded)
			case d.Cooldown > 0:
				line = st.Silver.Render(line + fmt.Sprintf("  cooldown %.0fs", d.Cooldown))
			}
			drv = append(drv, "  "+line)
		}
		for _, why := range order {
			sites := grouped[why]
			drv = append(drv, "  "+st.Dim.Render(trunc(fmt.Sprintf("%d excluded (%s): %s", len(sites), why, strings.Join(sites, " ")), max(20, w-4))))
		}
		head("WrAPI drivers (--rank)", n)
		if s.d.DrvErr != "" {
			b.WriteString(st.Danger.Render("  "+trunc(s.d.DrvErr, max(20, w-4))) + "\n")
		} else if len(s.d.Drivers) == 0 {
			b.WriteString(st.Dim.Render("  no wrapi CLI on PATH") + "\n")
		}
		b.WriteString(strings.Join(drv, "\n"))
		if len(drv) > 0 {
			b.WriteString("\n")
		}
	}
	if r == nil || r.At.IsZero() {
		return clip(b.String()+st.Dim.Render("loading report…"), w, h)
	}
	var prov [][]string
	var models []string
	for _, p := range r.Providers {
		if p.Kind == provider.KindLocal && p.Extra != nil {
			loaded := map[string]bool{}
			for _, m := range strs(p.Extra["loaded"]) {
				loaded[m] = true
			}
			for _, m := range strs(p.Extra["installed"]) {
				if contains(s.filter, m, p.Provider) {
					if loaded[m] {
						m = st.Accent.Render(m + " (loaded)")
					}
					models = append(models, m)
				}
			}
		}
		if contains(s.filter, p.Provider, p.Kind, p.State) {
			prov = append(prov, []string{providerStyle(st, p.Provider).Render(p.Provider), p.Kind, p.State, trunc(orDash(p.Summary), max(20, w-40))})
		}
	}
	head("Providers", len(prov))
	b.WriteString(st.Table([]string{"PROVIDER", "KIND", "STATE", "SUMMARY"}, prov, nil))
	head("Local models", len(models))
	b.WriteString(wrapWords(models, "  ", max(20, w-2)))
	repos := map[string]int{}
	var sess []string
	for _, x := range r.Sessions {
		repo := filepath.Dir(filepath.Dir(x.Dir))
		repos[repo]++
		if contains(s.filter, x.ID, x.Title, repo) && x.State != session.Done {
			sess = append(sess, fmt.Sprintf("  %-32s %-8s %s", x.ID, x.State, st.Dim.Render(repo)))
		}
	}
	var rl []string
	for p, n := range repos {
		if contains(s.filter, p) {
			rl = append(rl, fmt.Sprintf("  %s %s", p, st.Dim.Render(fmt.Sprintf("%d sessions", n))))
		}
	}
	sort.Strings(rl)
	head("Repos with sessions", len(rl))
	if len(rl) > 0 {
		b.WriteString(strings.Join(rl, "\n") + "\n")
	}
	head("Open sessions", len(sess))
	if len(sess) > 0 {
		b.WriteString(strings.Join(sess, "\n") + "\n")
	}
	return clip(b.String(), w, h)
}

// wrapWords lays items out in lines of at most width cells, indent first.
func wrapWords(items []string, indent string, width int) string {
	var b strings.Builder
	line := indent
	for _, it := range items {
		if line != indent && lipgloss.Width(line)+2+lipgloss.Width(it) > width {
			b.WriteString(line + "\n")
			line = indent
		}
		if line != indent {
			line += "  "
		}
		line += it
	}
	if line != indent {
		b.WriteString(line + "\n")
	}
	return b.String()
}
