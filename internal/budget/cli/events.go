package cli

import (
	"fmt"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/budget/events"
	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
	"github.com/spf13/cobra"
)

func eventsCmd(e *env) *cobra.Command {
	var (
		days   int
		asJSON bool
		base   float64
		chunks bool
	)
	c := &cobra.Command{
		Use:   "events",
		Short: "Free resets and limit-ratio changes (promos) detected in the sample history",
		Long: "Scans the snapshots for early (free) 5h/7d resets and for a lasting change of the\n" +
			"5h:7d ratio r = Δu7/Δu5 (a promo that resizes one window). Read-only.",
		Example: "  claude-budget events\n  claude-budget events --days 14 --chunks",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if days < 1 {
				return fmt.Errorf("--days must be >= 1")
			}
			now := time.Now()
			snaps, err := snap.Load(e.cfg.Snapshots, now.Add(-time.Duration(days)*24*time.Hour).Unix())
			if err != nil {
				return err
			}
			s := events.FromSnapshots(snaps)
			cfg := events.Config{Base: base}
			ev := events.Detect(s, cfg)
			cur, _ := events.Regimes(s, cfg)
			if asJSON {
				return printJSON(map[string]any{"events": ev, "regime": cur, "samples": len(s)})
			}
			if chunks {
				for _, k := range events.Chunks(s, cfg) {
					fmt.Printf("chunk %s → %s  Δu5 %3.0f pp  Δu7 %3.0f pp  r %.3f\n", k.Start.Local().Format("01-02 15:04"),
						k.End.Local().Format("01-02 15:04"), k.D5*100, k.D7*100, k.R())
				}
			}
			for _, x := range ev {
				fmt.Println(x.String())
			}
			fmt.Printf("%d samples, %d events · current r %.3f\n", len(s), len(ev), cur.R)
			return nil
		},
	}
	c.Flags().IntVar(&days, "days", 14, "days of history to scan")
	c.Flags().BoolVar(&asJSON, "json", false, "JSON output")
	c.Flags().Float64Var(&base, "base", 0, "baseline r = Δu7/Δu5 (default: the detector's measured constant)")
	c.Flags().BoolVar(&chunks, "chunks", false, "also print the pooled ratio chunks")
	return c
}
