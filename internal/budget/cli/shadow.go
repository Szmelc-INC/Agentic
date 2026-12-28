package cli

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/budget/calc"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/plan"
	"github.com/Szmelc-INC/Agentic/internal/budget/shadow"
	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
	"github.com/Szmelc-INC/Agentic/internal/budget/source"
	"github.com/Szmelc-INC/Agentic/internal/transcript"
)

func shadowFiles() shadow.Files {
	return shadow.Files{State: config.ShadowStatePath(), Log: config.ShadowLogPath(), Projects: transcript.ProjectsRoot()}
}

// shadowCap runs the learned cap next to the plan. It never fails the plan: nil
// without a live reading or on any error.
func shadowCap(r calc.Reading, now time.Time, k plan.Consts) *shadow.Cap {
	if !r.Live() {
		return nil
	}
	c, err := shadowFiles().Run(r, now, k)
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-budget: shadow:", err)
		return nil
	}
	return &c
}

func shadowCmd(e *env) *cobra.Command {
	var (
		asJSON, replay bool
		c              = plan.Defaults()
	)
	cmd := &cobra.Command{
		Use:   "shadow",
		Short: "Compare the learned 5h agent cap with the constant one (plan's shadow mode)",
		Long: "Every live `plan` also runs a cap that learns the 5h burn per agent-minute. It\n" +
			"changes nothing yet: about every 15 minutes it logs both forecasts next to the\n" +
			"real burn. This command adds the log up.\n\n" +
			"The learned bound should be exceeded in about 5% of the active checks. More means\n" +
			"it promises too much; a sum far above the real burn means it wastes allowance.\n\n" +
			"--replay ignores the log and runs the same steps over the recorded usage-endpoint\n" +
			"readings and the Claude Code transcripts still on disk (times only, no content).",
		Example: "  claude-budget shadow\n  claude-budget shadow --replay --json | jq .miss_upper",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rows, err := shadow.LoadRows(config.ShadowLogPath())
			if replay {
				rows, err = replayRows(e, cmd, c)
			}
			if err != nil {
				return err
			}
			s := shadow.Summarize(rows)
			if asJSON {
				return printJSONLine(s)
			}
			if s.Rows == 0 {
				fmt.Println("no checks yet: the log grows with every live `claude-budget plan`")
				return nil
			}
			day := func(t time.Time) string { return t.Local().Format("Jan 2 15:04") }
			fmt.Printf("%s to %s: %d checks, %d active, %d idle, %d skipped\n", day(s.From), day(s.To), s.Rows, s.Active, s.Idle, s.Skipped)
			if s.Active > 0 {
				per := func(v float64) string { return fmt.Sprintf("%.4f", v/s.AgentMin) }
				fmt.Printf("%-14s %8s  %14s  %s\n", "", "5h", "per agent-min", "exceeded in")
				fmt.Printf("%-14s %7.0f%%  %14s\n", "real burn", s.Spent*100, per(s.Spent))
				fmt.Printf("%-14s %7.0f%%  %14s  %.0f%%\n", "constant", s.Const*100, per(s.Const), s.MissConst*100)
				fmt.Printf("%-14s %7.0f%%  %14s\n", "learned mean", s.Mean*100, per(s.Mean))
				fmt.Printf("%-14s %7.0f%%  %14s  %.0f%% (goal 5%%)\n", "learned bound", s.Upper*100, per(s.Upper), s.MissUpper*100)
			}
			if s.MainMin > 0 && s.MainMin < s.AgentMin {
				fmt.Printf("subagents count as agents: %.2f agents per main session\n", s.AgentMin/s.MainMin)
			}
			fmt.Printf("agents: the learned plan allows fewer after %d checks, more after %d\n", s.Fewer, s.More)
			if s.IdleSpent > 0 {
				fmt.Printf("burnt without a local agent: %.1f%% of a 5h window\n", s.IdleSpent*100)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the summary as one JSON object")
	cmd.Flags().BoolVar(&replay, "replay", false, "run over recorded readings and transcripts instead of the log")
	return cmd
}

func replayRows(e *env, cmd *cobra.Command, c plan.Consts) ([]shadow.Row, error) {
	k, err := planConsts(e, cmd, c)
	if err != nil {
		return nil, err
	}
	snaps, err := snap.Load(config.OAuthSamplesPath(), 0)
	if err != nil {
		return nil, err
	}
	var rs []calc.Reading
	for _, s := range snaps {
		if !s.HasH5() || !s.HasD7() {
			continue
		}
		rs = append(rs, calc.Reading{Src: source.OAuthSrc, At: time.Unix(s.TS, 0), U5: *s.H5 / 100, R5: time.Unix(*s.H5Reset, 0),
			U7: *s.D7 / 100, R7: time.Unix(*s.D7Reset, 0)})
	}
	if len(rs) == 0 {
		return nil, nil
	}
	t, err := shadow.ReadTracks(transcript.ProjectsRoot(), rs[0].At)
	if err != nil {
		return nil, err
	}
	return shadow.Replay(rs, k, t), nil
}
