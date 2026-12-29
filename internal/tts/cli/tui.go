package cli

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/tts"
)

func tuiCmd(e *Env) *cobra.Command {
	return &cobra.Command{Use: "tui", Short: "Type a text and hear it (same as bare `tts`)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runTUI(cmd.Context(), e) }}
}

func runTUI(ctx context.Context, e *Env) error {
	_, err := tea.NewProgram(newModel(ctx, e), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	return err
}

type spoken struct {
	id  int
	err error
}

type model struct {
	ctx    context.Context
	e      *Env
	text   textarea.Model
	engine string
	voice  string
	lang   string // "" = detected
	speed  float64
	help   bool
	width  int
	id     int
	cancel context.CancelFunc // not nil while speaking
	note   string
	bad    bool
	speak  func(ctx context.Context, q tts.Speech) error
}

func newModel(ctx context.Context, e *Env) model {
	t := textarea.New()
	t.Placeholder = "Wpisz tekst… / Type a text…"
	t.ShowLineNumbers = false
	t.CharLimit = tts.MaxInput
	t.SetHeight(8)
	t.Focus()
	return model{ctx: ctx, e: e, text: t, engine: e.Cfg.Engine, voice: e.Cfg.Voice, speed: 1, width: 80,
		speak: func(ctx context.Context, q tts.Speech) error {
			quiet := *e
			quiet.JSON = true // no text over the screen
			return say(ctx, &quiet, q, "")
		}}
}

func (m model) Init() tea.Cmd { return textarea.Blink }

func next(list []string, cur string) string {
	return list[(slices.Index(list, cur)+1)%len(list)]
}

func (m model) voices() []string {
	out := []string{""}
	n := m.engine
	if n == tts.Auto { // names every engine understands
		return append(out, "female", "male")
	}
	return append(out, tts.Engines[n].Voices()...)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.text.SetWidth(max(20, msg.Width-4))
		m.text.SetHeight(max(3, msg.Height-10))
		return m, nil
	case spoken:
		if msg.id != m.id {
			return m, nil // stopped or replaced meanwhile
		}
		m.cancel, m.note, m.bad = nil, "done", false
		if msg.err != nil {
			m.note, m.bad = msg.err.Error(), true
		}
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "ctrl+q":
			m.stop()
			return m, tea.Quit
		case "esc":
			if m.cancel != nil {
				m.stop()
				m.note, m.bad = "stopped", false
			}
			m.help = false
			return m, nil
		case "f1":
			m.help = !m.help
			return m, nil
		case "ctrl+s", "f5":
			return m.say()
		case "tab":
			m.engine, m.voice = next(append([]string{tts.Auto}, tts.EngineNames()...), m.engine), ""
			return m, nil
		case "ctrl+v", "f2":
			m.voice = next(m.voices(), m.voice)
			return m, nil
		case "ctrl+l", "f3":
			m.lang = next([]string{"", "pl", "en"}, m.lang)
			return m, nil
		case "alt+up":
			m.speed = min(4, m.speed+0.1)
			return m, nil
		case "alt+down":
			m.speed = max(0.25, m.speed-0.1)
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.text, cmd = m.text.Update(msg)
	return m, cmd
}

func (m *model) stop() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
		m.id++
	}
}

func (m model) say() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.text.Value())
	if text == "" {
		m.note, m.bad = "nothing to say", true
		return m, nil
	}
	m.stop()
	ctx, cancel := context.WithCancel(m.ctx)
	m.id++
	m.cancel, m.note, m.bad = cancel, "speaking…", false
	q := tts.Speech{Model: m.engine, Input: text, Language: m.lang, Speed: m.speed}
	q.SetVoice(m.voice)
	id, speak := m.id, m.speak
	return m, func() tea.Msg {
		defer cancel()
		err := speak(ctx, q)
		if errors.Is(err, context.Canceled) {
			err = nil
		}
		return spoken{id, err}
	}
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (m model) View() string {
	st := m.e.St
	item := func(k, v string) string { return st.Dim.Render(k+" ") + st.Silver.Render(v) }
	bar := strings.Join([]string{item("engine", m.engine), item("voice", or(m.voice, "default")), item("lang", or(m.lang, "auto")),
		item("speed", strings.TrimRight(strings.TrimRight(formatSpeed(m.speed), "0"), "."))}, "   ")
	note := st.Accent.Render(m.note)
	if m.bad {
		note = st.Danger.Render(m.note)
	}
	keys := "ctrl+s speak · esc stop · tab engine · F2 voice · F3 language · alt+↑↓ speed · F1 help · ctrl+c quit"
	body := m.text.View()
	if m.help {
		body = st.Box.Render(strings.Join([]string{
			"ctrl+s, F5    speak the text", "esc           stop", "tab           next engine (auto: GPU when free, else CPU)",
			"F2, ctrl+v    next voice", "F3, ctrl+l    language: auto, pl, en", "alt+up/down   speed", "F1            this help", "ctrl+c        quit",
		}, "\n"))
	}
	wrap := lipgloss.NewStyle().Width(max(20, m.width-2))
	return strings.Join([]string{st.Title.Render("tts"), "", bar, "", body, "", wrap.Render(note), wrap.Render(st.Dim.Render(keys))}, "\n")
}

func formatSpeed(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
