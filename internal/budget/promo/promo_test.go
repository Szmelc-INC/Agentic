package promo

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

func TestCandidates(t *testing.T) {
	const pre = "https://support.claude.com/en/articles/"
	sm := ""
	for _, u := range []string{
		pre + "1-claude-holiday-2025-usage-promotion", pre + "2-double-usage-limits-in-january",
		"https://claude.com/blog/higher-limits",
		// not promotions of the subscription windows:
		"https://support.claude.com/de/articles/1-claude-usage-promotion",
		pre + "10366389-how-can-i-get-higher-rate-limits-on-the-claude-api",
		pre + "12429409-extra-usage-credits", pre + "9797557-usage-limit-best-practices",
		pre + "11107691-why-is-a-coupon-or-promotion-not-available-for-my-account",
	} {
		sm += "<url><loc>" + u + "</loc></url>\n"
	}
	if got := Candidates([]byte(sm)); len(got) != 3 {
		t.Fatalf("got %d: %v", len(got), got)
	}
}

func TestParse(t *testing.T) {
	day := func(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		page   string
		factor float64
		until  time.Time
	}{
		{"<p>You get <b>2x</b> usage limits until January 3, 2027.</p>", 2, day(2027, 1, 3)},
		{"We are doubling Claude Code weekly limits through January 5", 2, day(2027, 1, 6)},
		{"1.5x your usage. The promotion ends on December 31, 2026", 1.5, day(2027, 1, 1)},
		{"Limits doubled until March 1, 2026.", 0, time.Time{}}, // over; "limits doubled" names no usage after it
		{"From December 21, 2026 at 11am PT to January 3, 2027 at 4pm PT, your usage goes twice as far on Pro. Use your reset by December 24 at 11:59pm PT.",
			2, time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)}, // support.claude.com, Holiday 2026
		{"<script>2x usage until January 3</script>Nothing here", 0, time.Time{}},
	} {
		if f, u := Parse([]byte(c.page), now); f != c.factor || !u.Equal(c.until) {
			t.Errorf("%q: %v %v, want %v %v", c.page, f, u, c.factor, c.until)
		}
	}
}

func TestScan(t *testing.T) {
	old, neu := "https://claude.com/blog/usage-promo-old", "https://claude.com/blog/double-usage"
	web := map[string]string{"sm": "<loc>" + old + "</loc>", old: "2x usage until January 9, 2026", neu: "2x usage until January 3, 2027"}
	down := false
	get := func(_ context.Context, u string) ([]byte, error) {
		if down && u != "sm" {
			return nil, errors.New("down")
		}
		return []byte(web[u]), nil
	}
	path := filepath.Join(t.TempDir(), "x", "promo.json")
	scan := func(want int, wantErr bool) {
		t.Helper()
		s, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		found, err := s.Scan(context.Background(), now, []string{"sm"}, get)
		if len(found) != want || (err != nil) != wantErr {
			t.Fatalf("found %v, err %v", found, err)
		}
		if err := s.Save(path); err != nil {
			t.Fatal(err)
		}
	}
	scan(0, false) // over
	web["sm"] += "<loc>" + neu + "</loc>"
	down = true
	scan(0, true)
	down = false
	scan(1, false) // retried
	scan(0, false)

	s := State{} // a promo that already runs at the first scan
	if found, err := s.Scan(context.Background(), now, []string{"sm"}, get); err != nil || len(found) != 1 || found[0].Source != neu {
		t.Fatalf("first scan: %v, %v", found, err)
	}
}

func TestActive(t *testing.T) {
	p := Promo{Factor: 2, Until: now.Add(time.Hour)}
	if p.Active(now) {
		t.Error("unconfirmed promo is active")
	}
	p.Confirmed = ByOwner
	if !p.Active(now) || p.Active(now.Add(2*time.Hour)) {
		t.Error("confirmed promo: want active only until its end")
	}
}
