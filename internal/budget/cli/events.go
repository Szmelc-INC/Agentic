package cli

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/budget/alert"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/events"
	"github.com/Szmelc-INC/Agentic/internal/budget/snap"
	"github.com/Szmelc-INC/Agentic/internal/budget/source"
)

const (
	eventDays = 14               // history the detector looks at
	oauthHole = 30 * time.Minute // without an endpoint reading this long, statusline samples fill in
)

// samples merges the exact endpoint readings with the statusline snapshots,
// which lag: they count only where the endpoint was silent.
func (e *env) samples(now time.Time, days int) ([]events.Sample, error) {
	since := now.Add(-time.Duration(days) * 24 * time.Hour).Unix()
	snaps, err := snap.Load(e.cfg.Snapshots, since)
	if err != nil || e.src == source.Snapshots {
		return events.FromSnapshots(snaps), err
	}
	exact, err := snap.Load(config.OAuthSamplesPath(), since)
	if err != nil {
		return nil, err
	}
	return events.FromSnapshots(mergeSnaps(exact, snaps)), nil
}

func mergeSnaps(exact, snaps []snap.Snapshot) []snap.Snapshot {
	out := append([]snap.Snapshot(nil), exact...)
	i := 0
	for _, s := range snaps {
		for i < len(exact) && exact[i].TS <= s.TS {
			i++
		}
		if i == 0 || s.TS-exact[i-1].TS > int64(oauthHole/time.Second) {
			out = append(out, s)
		}
	}
	return out
}

// watchEvents detects, logs and announces new events and publishes the measured
// ratio. It returns how many notifications failed (they retry next run).
func (e *env) watchEvents(now time.Time, st *alert.State, dry bool) (int, error) {
	s, err := e.samples(now, eventDays)
	if err != nil {
		return 0, err
	}
	store, err := events.LoadStore(config.EventsPath())
	if err != nil {
		return 0, err
	}
	c := events.Config{}
	found := events.Detect(s, c)
	cur, _ := events.Regimes(s, c)
	ok := events.Confirmed(s, cur, c)
	store.Merge(found, cur, ok, c)
	failed := 0
	for _, i := range store.Pending() {
		r := &store.Records[i]
		a := eventAlert(r.Event)
		if dry {
			fmt.Printf("would send [%s] %s: %s\n", a.Severity, a.Title, a.Desc)
			continue
		}
		if err := notify(e.cfg, a); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "notify %s failed: %v\n", a.ID, err)
			continue
		}
		r.Notified = true
		if r.Kind == events.FreeReset && r.Window == "7d" {
			st.Fired = map[string]bool{} // fresh allowance: thresholds and run-out may fire again
		}
		fmt.Printf("sent [%s] %s\n", a.Severity, a.Title)
	}
	if dry {
		k, _ := e.watchKeys(true)
		n, err := e.watchPromo(now, ratioChanged(store), true)
		return k + n, err
	}
	if err := store.Save(config.EventsPath()); err != nil {
		return failed, err
	}
	if err := events.SaveMeasured(config.RegimePath(),
		events.Measured{R: cur.R, Confirmed: ok, Since: cur.At, Updated: now}); err != nil {
		return failed, err
	}
	k, kerr := e.watchKeys(false)
	n, err := e.watchPromo(now, ratioChanged(store), false)
	if err == nil {
		err = kerr
	}
	return failed + k + n, err
}

// eventAlert is the message for one event (numbers only: channels may be public).
func eventAlert(ev events.Event) alert.Alert {
	a := alert.Alert{ID: ev.Kind, Severity: "ok", Desc: ev.String()}
	switch ev.Kind {
	case events.FreeReset:
		a.Title = fmt.Sprintf("Free Claude %s reset: +%.0f pp", ev.Window, ev.Gained*100)
		a.Fields = [][2]string{{"next reset", ev.NewReset.Local().Format("Mon Jan 2 15:04")}}
	case events.LimitsChanged:
		a.Title = fmt.Sprintf("Claude limits changed: one 5h window now costs %.1f%% of 7d", ev.R*100)
		if ev.Factor > 1 {
			a.Severity = "warn"
		}
		a.Fields = [][2]string{{"vs baseline", fmt.Sprintf("×%.2f", ev.Factor)}}
	}
	return a
}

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
		Long: "Scans the endpoint readings (statusline samples where those are missing) for early\n" +
			"(free) 5h/7d resets and for a lasting change of the 5h:7d ratio r = Δu7/Δu5, which\n" +
			"a promo that resizes one window causes. Read-only; watch logs and announces them.\n\n" +
			"Blind spot: a promo that scales both windows alike leaves r unchanged.",
		Example: "  claude-budget events\n  claude-budget events --days 14 --chunks",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if days < 1 {
				return fmt.Errorf("--days must be >= 1")
			}
			s, err := e.samples(time.Now(), days)
			if err != nil {
				return err
			}
			cfg := events.Config{Base: base}
			ev := events.Detect(s, cfg)
			cur, _ := events.Regimes(s, cfg)
			ok := events.Confirmed(s, cur, cfg)
			if asJSON {
				if ev == nil {
					ev = []events.Event{}
				}
				return printJSON(map[string]any{"events": ev, "samples": len(s),
					"regime": events.Measured{R: cur.R, Confirmed: ok, Since: cur.At, Updated: time.Now()}})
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
			state := "measured"
			if !ok {
				state = "assumed, too little history"
			}
			fmt.Printf("%d samples, %d events · one full 5h window = %.1f%% of 7d (%s)\n", len(s), len(ev), cur.R*100, state)
			return nil
		},
	}
	c.Flags().IntVar(&days, "days", eventDays, "days of history to scan")
	c.Flags().BoolVar(&asJSON, "json", false, "JSON output")
	c.Flags().Float64Var(&base, "base", 0, "baseline r = Δu7/Δu5 (default: the detector's measured constant)")
	c.Flags().BoolVar(&chunks, "chunks", false, "also print the pooled ratio chunks")
	return c
}
