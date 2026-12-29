package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Szmelc-INC/Agentic/internal/tts"
)

func words(list ...string) cobra.CompletionFunc {
	return cobra.FixedCompletions(list, cobra.ShellCompDirectiveNoFileComp)
}

func allVoices() []string {
	out := []string{"female", "male"}
	for _, n := range tts.EngineNames() {
		out = append(out, tts.Engines[n].Voices()...)
	}
	return out
}

func sayCmd(e *Env) *cobra.Command {
	var q tts.Speech
	var voice, file string
	cmd := &cobra.Command{
		Use: "say [TEXT...]", Aliases: []string{"speak"},
		Short: "Speak text (arguments or stdin), or write it to an audio file",
		Example: "  tts say \"Udało się!\"\n  tts say -f notes.txt --speed 1.2\n  tts say -o out.mp3 \"Hello\"\n" +
			"  tts say -o - --format opus \"Hi\" > hi.ogg",
		RunE: func(cmd *cobra.Command, args []string) error {
			out, _ := cmd.Flags().GetString("output")
			text, err := input(e, file, args)
			if err != nil {
				return err
			}
			q.Input = text
			q.SetVoice(voice)
			if q.Format == "" {
				q.Format = "wav"
				if ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(out)), "."); ext == "ogg" {
					q.Format = "opus"
				} else if ext != "" {
					q.Format = ext
				}
			}
			return say(cmd.Context(), e, q, out)
		},
	}
	f := cmd.Flags()
	f.StringP("output", "o", "", "write to this file instead of playing (- = stdout)")
	f.StringVarP(&file, "file", "f", "", "read the text from a file (- = stdin)")
	f.StringVarP(&q.Model, "engine", "e", "", "auto, "+strings.Join(tts.EngineNames(), ", ")+" (default: config)")
	f.StringVarP(&voice, "voice", "v", "", "voice of the engine, female, male, or an OpenAI voice name")
	f.StringVarP(&q.Language, "lang", "l", "", "pl or en (default: detected)")
	f.Float64VarP(&q.Speed, "speed", "s", 1, "0.25 to 4")
	f.StringVar(&q.Format, "format", "", strings.Join(tts.FormatNames, ", ")+" (default: from the file name, else wav)")
	_ = cmd.RegisterFlagCompletionFunc("engine", words(append([]string{tts.Auto}, tts.EngineNames()...)...))
	_ = cmd.RegisterFlagCompletionFunc("voice", words(allVoices()...))
	_ = cmd.RegisterFlagCompletionFunc("lang", words("pl", "en"))
	_ = cmd.RegisterFlagCompletionFunc("format", words(tts.FormatNames...))
	return cmd
}

func input(e *Env, file string, args []string) (string, error) {
	if len(args) > 0 && file != "" {
		return "", errors.New("give the text or --file, not both")
	}
	if len(args) > 0 && !(len(args) == 1 && args[0] == "-") {
		return strings.Join(args, " "), nil
	}
	if file != "" && file != "-" {
		b, err := os.ReadFile(file)
		return string(b), err
	}
	if f, ok := e.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) && len(args) == 0 && file == "" {
		return "", errors.New("nothing to say: give a text, --file or pipe it in")
	}
	b, err := io.ReadAll(io.LimitReader(e.In, 1<<20))
	return string(b), err
}

// say speaks through the server and plays or stores the audio.
func say(ctx context.Context, e *Env, q tts.Speech, out string) error {
	var player []string
	if out == "" {
		q.Format = "wav"
		var err error
		if player, err = findPlayer(e.Cfg.Player); err != nil {
			return err
		}
	}
	c := tts.NewClient(e.Cfg)
	if err := c.Ensure(ctx); err != nil {
		return err
	}
	res, err := c.Speak(ctx, q)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if why := res.Header.Get("X-TTS-Fallback"); why != "" && !e.JSON {
		fmt.Fprintln(e.Err, e.St.Dim.Render("spoken by "+res.Header.Get(tts.EngineHeader)+": "+why))
	}
	switch out {
	case "":
		return play(ctx, player, res.Body)
	case "-":
		_, err := io.Copy(e.Out, res.Body)
		return err
	}
	return store(out, q.Format, res.Body)
}

// store writes next to the target first, so that a failed request never leaves half a file.
func store(path, format string, r io.Reader) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	if format == "wav" {
		if err := tts.FixWAV(f); err != nil {
			return err
		}
	}
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func findPlayer(configured string) ([]string, error) {
	if configured != "" {
		return []string{"sh", "-c", configured}, nil
	}
	for _, p := range [][]string{
		{"mpv", "--no-config", "--no-video", "--really-quiet", "--no-terminal", "-"},
		{"ffplay", "-nodisp", "-autoexit", "-loglevel", "error", "-i", "pipe:0"},
		{"pw-play", "-"},
	} {
		if _, err := exec.LookPath(p[0]); err == nil {
			return p, nil
		}
	}
	return nil, errors.New("no audio player found (mpv, ffplay, pw-play): set `player` in the config or use --output")
}

func play(ctx context.Context, argv []string, r io.Reader) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = r
	if b, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w %s", argv[0], err, strings.TrimSpace(string(b)))
	}
	return nil
}

func serveCmd(e *Env) *cobra.Command {
	var listen string
	var exitIdle time.Duration
	cmd := &cobra.Command{
		Use: "serve", Short: "Run the OpenAI-compatible speech server", Args: cobra.NoArgs,
		Long: "Endpoints: POST /v1/audio/speech, GET /v1/models, GET /v1/audio/voices, GET /health.\n" +
			"Engines load on the first request and unload when idle. A GPU engine only runs while\n" +
			"`agentic gpu-gate` is open and ollama holds no model; it leaves the card within seconds otherwise.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if listen != "" {
				e.Cfg.Listen = listen
				if err := e.Cfg.Check(); err != nil {
					return err
				}
			}
			return serve(cmd.Context(), e, exitIdle)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "host:port (default: config, 127.0.0.1:8177)")
	cmd.Flags().DurationVar(&exitIdle, "exit-idle", 0, "stop after this long without a request (0 = never)")
	return cmd
}

func serve(ctx context.Context, e *Env, exitIdle time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l, err := net.Listen("tcp", e.Cfg.Listen)
	if err != nil {
		return err
	}
	pool := tts.NewPool(e.Cfg, e.Err)
	h := (&tts.Server{Pool: pool, Version: Version}).Handler()
	var active, last atomic.Int64
	last.Store(time.Now().UnixNano())
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			active.Add(1)
			defer func() { last.Store(time.Now().UnixNano()); active.Add(-1) }()
		}
		h.ServeHTTP(w, r)
	})}
	watched := make(chan struct{})
	go func() { pool.Watch(ctx); close(watched) }()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				srv.Close()
				return
			case <-t.C:
				if exitIdle > 0 && active.Load() == 0 && time.Since(time.Unix(0, last.Load())) > exitIdle {
					cancel()
				}
			}
		}
	}()
	fmt.Fprintf(e.Err, "tts %s listens on http://%s (engine %s)\n", Version, l.Addr(), e.Cfg.Engine)
	err = srv.Serve(l)
	cancel()
	<-watched
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func stopCmd(e *Env) *cobra.Command {
	return &cobra.Command{
		Use: "stop", Short: "Stop the background server that `tts say` started", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := tts.NewClient(e.Cfg).Health(cmd.Context())
			if errors.Is(err, syscall.ECONNREFUSED) {
				fmt.Fprintln(e.Out, "no server runs")
				return nil
			}
			if err != nil {
				return err
			}
			if h.PID <= 0 {
				return errors.New("the server does not tell its process id")
			}
			if err := syscall.Kill(h.PID, syscall.SIGTERM); err != nil {
				return err
			}
			fmt.Fprintln(e.Out, "stopped")
			return nil
		},
	}
}

func enginesCmd(e *Env) *cobra.Command {
	return &cobra.Command{
		Use: "engines", Aliases: []string{"status", "voices"}, Short: "Engines, their voices and whether they can run now", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := tts.NewClient(e.Cfg).Health(cmd.Context())
			up := err == nil
			if !up {
				h.Engines = tts.NewPool(e.Cfg, io.Discard).States(cmd.Context())
			}
			if e.JSON {
				return e.PrintJSON(map[string]any{"server": up, "listen": e.Cfg.Listen, "engine": e.Cfg.Engine, "engines": h.Engines})
			}
			var rows [][]string
			for _, s := range h.Engines {
				state := "ready"
				switch {
				case !s.Ready:
					state = "not installed"
				case s.Loaded:
					state = "loaded"
				case s.Blocked != "":
					state = "waits: " + s.Blocked
				}
				on := "CPU"
				if s.GPU {
					on = "GPU"
				}
				rows = append(rows, []string{s.Name, on, state, strings.Join(s.Voices, " "), s.License})
			}
			fmt.Fprintln(e.Out, e.St.Table([]string{"engine", "on", "state", "voices", "licence"}, rows, nil))
			state := "not running (`tts say` starts it)"
			if up {
				state = "http://" + e.Cfg.Listen + "/v1"
			}
			fmt.Fprintln(e.Out, "server:", state)
			return nil
		},
	}
}

func setupCmd(e *Env) *cobra.Command {
	return &cobra.Command{
		Use: "setup [ENGINE...]", Short: "Install engines and download their models (default: those of the config)",
		ValidArgs: tts.EngineNames(),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				for _, n := range []string{e.Cfg.CPUEngine, e.Cfg.GPUEngine, e.Cfg.Engine} {
					if n != "" && n != tts.Auto && !slices.Contains(args, n) {
						args = append(args, n)
					}
				}
			}
			for _, n := range args {
				eng, ok := tts.Engines[n]
				if !ok {
					return fmt.Errorf("unknown engine %q (have %v)", n, tts.EngineNames())
				}
				fmt.Fprintln(e.Err, e.St.Accent.Render("== "+n))
				if err := tts.Setup(eng, e.Err); err != nil {
					return err
				}
				fmt.Fprintf(e.Out, "%s is ready\n", n)
			}
			return nil
		},
	}
}

func configCmd(e *Env) *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Config file: path, show, init", Args: cobra.NoArgs}
	cmd.AddCommand(
		&cobra.Command{Use: "path", Short: "Print the path", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error {
			fmt.Fprintln(e.Out, tts.ConfigPath())
			return nil
		}},
		&cobra.Command{Use: "show", Short: "Print the settings in effect", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error {
			c, err := tts.LoadConfig(tts.ConfigPath())
			if c.APIKey != "" {
				c.APIKey = "(set)"
			}
			return errors.Join(e.PrintJSON(c), err)
		}},
		&cobra.Command{Use: "init", Short: "Write the defaults, unless the file exists", Args: cobra.NoArgs, RunE: func(*cobra.Command, []string) error {
			return tts.InitConfig(tts.ConfigPath())
		}},
	)
	return cmd
}
