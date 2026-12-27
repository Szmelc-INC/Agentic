package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/budget/alert"
	"github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/events"
	"github.com/Szmelc-INC/Agentic/internal/budget/promo"
)

const promoEvery = 12 * time.Hour // watch looks for announcements this often

// watchPromo scans for announcements when due, keeps the current promo up to
// date and announces new ones once. changed = the measured ratio left its
// baseline at that time (zero = it did not).
func (e *env) watchPromo(now, changed time.Time, dry bool) (int, error) {
	path := config.PromoPath()
	st, err := promo.Load(path)
	if err != nil {
		return 0, err
	}
	var scanErr error
	if !dry && now.Sub(time.Unix(st.Scanned, 0)) >= promoEvery {
		scanErr = e.scanPromos(&st, now)
	}
	c := st.Current
	if c != nil && c.Confirmed == "" && !changed.IsZero() && changed.After(c.Seen.AddDate(0, 0, -7)) {
		c.Confirmed, c.Notified = promo.ByRatio, false
	}
	failed := 0
	if c != nil && !c.Notified {
		a := alert.Alert{ID: "promo", Severity: "ok", Title: "Claude " + c.String(), Desc: "Source: " + c.Source}
		if c.Confirmed == "" {
			a.Desc += "\nNot used for planning until confirmed: `claude-budget promo confirm`."
		}
		if dry {
			fmt.Printf("would send [%s] %s\n", a.Severity, a.Title)
		} else if err := notify(e.cfg, a); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "notify %s failed: %v\n", a.ID, err)
		} else {
			c.Notified = true
			fmt.Printf("sent [%s] %s\n", a.Severity, a.Title)
		}
	}
	if dry {
		return failed, nil
	}
	if err := st.Save(path); err != nil {
		return failed, err
	}
	return failed, scanErr
}

// scanPromos looks at the public pages and adopts the newest announcement,
// unless a confirmed promo is still running.
func (e *env) scanPromos(st *promo.State, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	get := e.fetch
	if get == nil {
		get = promo.Fetch
	}
	found, err := st.Scan(ctx, now, promo.Sitemaps, get)
	for i := range found {
		if st.Current == nil || !st.Current.Active(now) {
			st.Current = &found[i]
		}
	}
	return err
}

// ratioChanged is when the ratio last left the baseline (zero: it is there).
func ratioChanged(s events.Store) time.Time {
	var at time.Time
	for _, r := range s.Records {
		if r.Kind == events.LimitsChanged {
			at = time.Time{}
			if r.Factor != 1 {
				at = r.At
			}
		}
	}
	return at
}

func parseUntil(s string) (time.Time, error) {
	for _, l := range []string{time.DateOnly, "2006-01-02 15:04", time.RFC3339} {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--until %q: want YYYY-MM-DD, \"YYYY-MM-DD HH:MM\" or RFC 3339", s)
}

func promoCmd(e *env) *cobra.Command {
	var asJSON bool
	edit := func(f func(*promo.State, time.Time) error) error {
		st, err := promo.Load(config.PromoPath())
		if err != nil {
			return err
		}
		now := time.Now()
		if err := f(&st, now); err != nil {
			return err
		}
		if err := st.Save(config.PromoPath()); err != nil {
			return err
		}
		fmt.Println(promoLine(st))
		return nil
	}
	c := &cobra.Command{
		Use:   "promo",
		Short: "The current usage promotion: show, set, confirm, clear, scan for one",
		Long: "A confirmed promotion that ends before the 7d reset becomes the deadline of the\n" +
			"burn window (plan, autopilot). watch looks for announcements on the public\n" +
			"support and blog sitemaps every 12 h; an announced promo stays unconfirmed, and\n" +
			"without effect, until you confirm it or the measured 5h:7d ratio changes.",
		Example: "  claude-budget promo\n  claude-budget promo set --factor 2 --until 2027-01-03",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			st, err := promo.Load(config.PromoPath())
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(map[string]any{"current": st.Current})
			}
			fmt.Println(promoLine(st))
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "JSON output")
	var factor float64
	var until, src string
	set := &cobra.Command{Use: "set", Short: "Set a promotion you know about (confirmed)", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return edit(func(st *promo.State, now time.Time) error {
				t, err := parseUntil(until)
				if err != nil {
					return err
				}
				if !t.After(now) || factor <= 0 {
					return fmt.Errorf("want --until in the future and --factor > 0")
				}
				st.Current = &promo.Promo{Factor: factor, Until: t, Source: src, Seen: now, Confirmed: promo.ByOwner, Notified: true}
				return nil
			})
		}}
	set.Flags().Float64Var(&factor, "factor", 2, "how many times the normal usage")
	set.Flags().StringVar(&until, "until", "", "end: YYYY-MM-DD (its start), \"YYYY-MM-DD HH:MM\" or RFC 3339")
	set.Flags().StringVar(&src, "source", "manual", "URL or note")
	_ = set.MarkFlagRequired("until")
	c.AddCommand(set,
		&cobra.Command{Use: "confirm", Short: "Confirm the announced promotion", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				return edit(func(st *promo.State, now time.Time) error {
					if st.Current == nil || !st.Current.Until.After(now) {
						return fmt.Errorf("no running promo with a known end: use promo set")
					}
					st.Current.Confirmed = promo.ByOwner
					return nil
				})
			}},
		&cobra.Command{Use: "clear", Short: "Forget the current promotion", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				return edit(func(st *promo.State, _ time.Time) error { st.Current = nil; return nil })
			}},
		&cobra.Command{Use: "scan", Short: "Look for announcements now", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return edit(e.scanPromos) }})
	return c
}

func promoLine(st promo.State) string {
	s := "no usage promo known"
	if p := st.Current; p != nil {
		s = p.String() + " · " + p.Source
		if !p.Until.IsZero() && !p.Until.After(time.Now()) {
			s = strings.Replace(s, "usage", "usage (over)", 1)
		}
	}
	if st.Scanned > 0 {
		s += " · last scan " + time.Unix(st.Scanned, 0).Format("2006-01-02 15:04")
	}
	return s
}
