// Package promo keeps the active usage promotion (factor, end, source) and
// looks for announcements of one on public Anthropic pages.
//
// An announcement alone changes nothing: a promo counts for planning only once
// it is confirmed, by the owner or by a measured change of the 5h:7d ratio.
package promo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Who confirmed a promo.
const (
	ByOwner = "owner"
	ByRatio = "ratio" // the measured 5h:7d ratio changed after it was announced
)

// Promo is one usage promotion.
type Promo struct {
	Factor    float64   `json:"factor,omitempty"` // 0 = not stated
	Until     time.Time `json:"until,omitzero"`   // zero = not stated
	Source    string    `json:"source"`           // URL or a note
	Seen      time.Time `json:"seen"`
	Confirmed string    `json:"confirmed,omitempty"`
	Notified  bool      `json:"notified,omitempty"`
}

// Active reports whether p is confirmed and still running.
func (p Promo) Active(now time.Time) bool {
	return p.Confirmed != "" && p.Until.After(now)
}

// String is a one-line summary (safe for public channels).
func (p Promo) String() string {
	s := "usage promo"
	if p.Factor > 0 {
		s = fmt.Sprintf("%gx usage", p.Factor)
	}
	if p.Until.IsZero() {
		s += ", end not stated"
	} else {
		s += " until " + p.Until.Local().Format("2006-01-02 15:04")
	}
	if p.Confirmed == "" {
		return s + " (unconfirmed)"
	}
	return s + " (confirmed: " + p.Confirmed + ")"
}

// State is the promo file.
type State struct {
	Current *Promo   `json:"current,omitempty"`
	Pages   []string `json:"pages,omitempty"` // matching pages already looked at
	Scanned int64    `json:"scanned,omitempty"`
}

// Load reads path; a missing file is an empty state.
func Load(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

// Save writes s atomically.
func (s State) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".promo-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(b, '\n'))
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Deadline is reset, or the end of a confirmed promo when that comes first,
// with a note that says so.
func (s State) Deadline(now, reset time.Time) (time.Time, string) {
	c := s.Current
	if c == nil || !c.Active(now) {
		return reset, ""
	}
	if c.Until.Before(reset) {
		return c.Until, c.String() + ", usage costs more after that"
	}
	return reset, c.String()
}

// Sitemaps list the pages where a promotion would be announced.
var Sitemaps = []string{"https://support.claude.com/sitemap.xml", "https://claude.com/sitemap.xml"}

var (
	locRe  = regexp.MustCompile(`<loc>\s*(https://[^<\s]+?)\s*</loc>`)
	langRe = regexp.MustCompile(`^https://support\.claude\.com/(?:[a-z]{2}(?:-[A-Za-z]{2,4})?)/`)
	// a promotion word and a usage word, in either order, in the page's slug
	promoRe = regexp.MustCompile(`(?i)(promo|bonus|double|doubling|2x|increased?|extra|higher|holiday)`)
	usageRe = regexp.MustCompile(`(?i)(usage|limits?)\b`)
	apiRe   = regexp.MustCompile(`(?i)(api|enterprise|team|credits?)\b`)
)

// Candidates picks the pages of a sitemap whose address reads like a usage
// promotion (English or language-neutral ones only).
func Candidates(sitemap []byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range locRe.FindAllSubmatch(sitemap, -1) {
		u := html.UnescapeString(string(m[1]))
		if langRe.MatchString(u) && !strings.HasPrefix(u, "https://support.claude.com/en/") {
			continue
		}
		slug := u[strings.LastIndex(strings.TrimRight(u, "/"), "/")+1:]
		if seen[u] || !promoRe.MatchString(slug) || !usageRe.MatchString(slug) || apiRe.MatchString(slug) {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

var (
	dropRe   = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)>`)
	tagRe    = regexp.MustCompile(`<[^>]+>`)
	spaceRe  = regexp.MustCompile(`\s+`)
	factorRe = regexp.MustCompile(`(?i)\b(\d(?:\.\d)?)\s?[x×]\s+(?:the\s+|your\s+|more\s+)?(?:\w+\s+){0,2}?(?:usage|limits?)|\bdoubl(?:e[ds]?|ing)\s+(?:\w+\s+){0,4}?(?:usage|limits?)|\b(?:usage|limits?)\s+(?:\w+\s+){0,3}?twice as (?:far|much|high)`)
	// "ends December 31, 2026 at 4pm PT", and the end of "From December 21, 2026 at 11am PT to January 3, 2027"
	untilRe = regexp.MustCompile(`(?i)\b(until|through|ends?(?:\s+on)?|expires?(?:\s+on)?|from\s+` + dateRe + `\s+(?:to|until|through))\s+` + dateRe)
)

const dateRe = `(?:\d{1,2}(?::\d\d)?\s*[ap]\.?m\.?\s*(?:[A-Z]{2,3}\s*)?(?:on\s+)?)?(?:january|february|march|april|may|june|july|august|september|october|november|december)\s+\d{1,2}\b(?:st|nd|rd|th)?(?:,?\s+\d{4})?(?:,?\s+at\s+\d{1,2}(?::\d\d)?\s*[ap]\.?m\.?(?:\s*(?:PT|PST|PDT|ET|EST|EDT|UTC|GMT)\b)?)?`

var (
	dayRe   = regexp.MustCompile(`(?i)([a-z]{3,9})\s+(\d{1,2})(?:st|nd|rd|th)?(?:,?\s+(\d{4}))?(?:,?\s+at\s|$)`)
	clockRe = regexp.MustCompile(`(?i)(\d{1,2})(?::(\d\d))?\s*([ap])\.?m\.?(?:\s*(PT|PST|PDT|ET|EST|EDT|UTC|GMT)\b)?`)
)

// zone maps the time zones the announcements use.
func zone(s string, def *time.Location) *time.Location {
	name, off := "", 0
	switch strings.ToUpper(s) {
	case "PT", "PST", "PDT":
		name, off = "America/Los_Angeles", -8
	case "ET", "EST", "EDT":
		name, off = "America/New_York", -5
	case "UTC", "GMT":
		return time.UTC
	default:
		return def
	}
	if l, err := time.LoadLocation(name); err == nil {
		return l
	}
	return time.FixedZone(s, off*3600)
}

// date parses one dateRe match; clock tells whether it names a time of day.
func date(s string, now time.Time) (t time.Time, clock, ok bool) {
	m := dayRe.FindStringSubmatch(s)
	if m == nil {
		return t, false, false
	}
	loc, h, min := now.Location(), 0, 0
	if c := clockRe.FindStringSubmatch(s); c != nil {
		clock, loc = true, zone(c[4], loc)
		h, _ = strconv.Atoi(c[1])
		min, _ = strconv.Atoi(c[2])
		h %= 12
		if strings.EqualFold(c[3], "p") {
			h += 12
		}
	}
	year := m[3]
	if year == "" {
		year = strconv.Itoa(now.Year())
	}
	t, err := time.ParseInLocation("January 2 2006", strings.ToUpper(m[1][:1])+strings.ToLower(m[1][1:])+" "+m[2]+" "+year, loc)
	if err != nil {
		return t, false, false
	}
	t = time.Date(t.Year(), t.Month(), t.Day(), h, min, 0, 0, loc)
	if m[3] == "" && t.Before(now.AddDate(0, 0, -1)) {
		t = t.AddDate(1, 0, 0)
	}
	return t, clock, true
}

// Parse reads factor and end from a page. Without a time of day "until D" ends
// when D starts (the cautious reading) and the other wordings include D. A
// date without a year is the next one after now. With several future ends the
// first one counts; ends in the past are ignored.
func Parse(page []byte, now time.Time) (factor float64, until time.Time) {
	t := dropRe.ReplaceAllString(string(page), " ")
	t = spaceRe.ReplaceAllString(html.UnescapeString(tagRe.ReplaceAllString(t, " ")), " ")
	if m := factorRe.FindStringSubmatch(t); m != nil {
		factor = 2
		if m[1] != "" {
			factor, _ = strconv.ParseFloat(m[1], 64)
		}
	}
	for _, m := range untilRe.FindAllStringSubmatch(t, -1) {
		d, clock, ok := date(strings.TrimSpace(m[0][len(m[1]):]), now)
		if !ok {
			continue
		}
		if !clock && !strings.HasSuffix(strings.ToLower(m[1]), "until") {
			d = d.AddDate(0, 0, 1)
		}
		if d.After(now) && (until.IsZero() || d.Before(until)) {
			until = d
		}
	}
	return factor, until
}

// Fetch gets one public page. It sends nothing but the address.
func Fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "claude-budget")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

// Scan looks for promotion pages it has not seen yet and returns what it
// found (at most 5 per scan): announcements that name an end still ahead. A
// page is marked as seen only once it was read.
func (s *State) Scan(ctx context.Context, now time.Time, sitemaps []string, fetch func(context.Context, string) ([]byte, error)) ([]Promo, error) {
	seen := map[string]bool{}
	for _, p := range s.Pages {
		seen[p] = true
	}
	var found []Promo
	var errs []error
	for _, sm := range sitemaps {
		b, err := fetch(ctx, sm)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, u := range Candidates(b) {
			if seen[u] || len(found) == 5 {
				continue
			}
			page, err := fetch(ctx, u)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if f, until := Parse(page, now); !until.IsZero() {
				found = append(found, Promo{Factor: f, Until: until, Source: u, Seen: now})
			}
			seen[u] = true
			s.Pages = append(s.Pages, u)
		}
	}
	s.Scanned = now.Unix()
	return found, errors.Join(errs...)
}
