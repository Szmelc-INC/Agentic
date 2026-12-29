package tts

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	plWords = wordSet("i w z na do nie to jest się że o jak co ale tak dla po od czy ten ta te już mnie mi ci cię jestem masz mam może dzień dobry cześć hej dzisiaj teraz tylko bardzo")
	enWords = wordSet("the a an and of to in is it that you for on with this are was be have not i we what do hello hi can my your from at but")
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// DetectLang tells Polish from English; def answers when the text gives no hint.
func DetectLang(text, def string) string {
	low := strings.ToLower(text)
	pl, en := 0, 0
	for _, r := range low {
		if strings.ContainsRune("ąćęłńśźż", r) { // ó also occurs in names and loanwords
			pl += 2
		}
	}
	for _, w := range strings.FieldsFunc(low, func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' }) {
		if plWords[w] {
			pl++
		}
		if enWords[w] {
			en++
		}
	}
	switch {
	case pl > en:
		return "pl"
	case en > pl:
		return "en"
	}
	return def
}

// Polish numbers as words. The small CPU model misreads digits (129,99 came out as 1299, 15% as 50%),
// so digits are spelled before they reach it. Bare integers stay in the nominative.
var (
	plOnes     = strings.Fields("zero jeden dwa trzy cztery pięć sześć siedem osiem dziewięć dziesięć jedenaście dwanaście trzynaście czternaście piętnaście szesnaście siedemnaście osiemnaście dziewiętnaście")
	plTens     = strings.Fields("_ _ dwadzieścia trzydzieści czterdzieści pięćdziesiąt sześćdziesiąt siedemdziesiąt osiemdziesiąt dziewięćdziesiąt")
	plHundreds = strings.Fields("_ sto dwieście trzysta czterysta pięćset sześćset siedemset osiemset dziewięćset")
	// Ordinals without their ending: +ego (14 marca), +ej (o 17:30).
	plOrdOnes = strings.Fields("zerow pierwsz drugi trzeci czwart piąt szóst siódm ósm dziewiąt dziesiąt jedenast dwunast trzynast czternast piętnast szesnast siedemnast osiemnast dziewiętnast")
	plOrdTens = strings.Fields("_ _ dwudziest trzydziest czterdziest pięćdziesiąt sześćdziesiąt siedemdziesiąt osiemdziesiąt dziewięćdziesiąt")
)

// plForm picks złoty / złote / złotych.
func plForm(n int, one, few, many string) string {
	switch d, h := n%10, n%100; {
	case n == 1:
		return one
	case d >= 2 && d <= 4 && (h < 12 || h > 14):
		return few
	}
	return many
}

func plCardinal(n int) string {
	if n == 0 {
		return plOnes[0]
	}
	var out []string
	for _, g := range []struct {
		size           int
		one, few, many string
	}{{1_000_000_000, "miliard", "miliardy", "miliardów"}, {1_000_000, "milion", "miliony", "milionów"}, {1000, "tysiąc", "tysiące", "tysięcy"}} {
		if q := n / g.size; q > 0 {
			if q > 1 {
				out = append(out, plCardinal(q))
			}
			out = append(out, plForm(q, g.one, g.few, g.many))
			n %= g.size
		}
	}
	if n >= 100 {
		out = append(out, plHundreds[n/100])
		n %= 100
	}
	if n >= 20 {
		out = append(out, plTens[n/10])
		n %= 10
	}
	if n > 0 {
		out = append(out, plOnes[n])
	}
	return strings.Join(out, " ")
}

// plOrdinal is the ordinal of 0..99 with an ending ("ego", "ej").
func plOrdinal(n int, end string) string {
	add := func(stem string) string {
		if end == "ej" && strings.HasSuffix(stem, "gi") { // drugi: drugiego, drugiej
			return stem + "ej"
		}
		return stem + end
	}
	if n < 20 {
		return add(plOrdOnes[n])
	}
	s := add(plOrdTens[n/10])
	if n%10 > 0 {
		s += " " + add(plOrdOnes[n%10])
	}
	return s
}

// plYear is a year in the genitive: 2027 → dwa tysiące dwudziestego siódmego.
func plYear(y int) string {
	switch {
	case y == 2000:
		return "dwutysięcznego"
	case y%100 == 0:
		return plCardinal(y)
	}
	return plCardinal(y/100*100) + " " + plOrdinal(y%100, "ego")
}

// plDecimal reads "2,5" as "dwa przecinek pięć" and "0,05" as "zero przecinek zero pięć".
func plDecimal(whole, frac string) (string, bool) {
	w, err := strconv.Atoi(whole)
	if err != nil || int64(w) >= 1_000_000_000_000 {
		return "", false
	}
	s := plCardinal(w)
	if frac == "" {
		return s, true
	}
	s += " przecinek"
	for len(frac) > 1 && frac[0] == '0' {
		s, frac = s+" zero", frac[1:]
	}
	if len(frac) > 3 {
		for _, d := range frac {
			s += " " + plOnes[d-'0']
		}
		return s, true
	}
	f, _ := strconv.Atoi(frac)
	return s + " " + plCardinal(f), true
}

var (
	rePlGroup = regexp.MustCompile(`\b(\d{1,3})((?:[ \x{00a0}\x{202f}]\d{3})+)\b`)
	rePlDate  = regexp.MustCompile(`\b(0?[1-9]|[12]\d|3[01]) (stycznia|lutego|marca|kwietnia|maja|czerwca|lipca|sierpnia|września|października|listopada|grudnia)\b(?: ([12]\d{3})\b)?`)
	rePlYear  = regexp.MustCompile(`\b([12]\d{3}) (roku\b|r\.)( \p{Ll})?`)
	rePlTime  = regexp.MustCompile(`\b((?i:o|od|do|po|przed|około) )?([01]?\d|2[0-3]):([0-5]\d)\b`)
	rePlMoney = regexp.MustCompile(`\b(\d+)(?:,(\d{2}))? ?(?:zł|PLN)([^\p{L}]|$)`)
	rePlPct   = regexp.MustCompile(`\b(\d+)(?:[,.](\d+))? ?%`)
	rePlNum   = regexp.MustCompile(`(^|[^\p{L}\d.,:_-])(\d+)(?:,(\d+))?([^\p{L}\d.,:_-]|[.,:-](?:[^\d]|$)|$)`)
)

func sub(re *regexp.Regexp, s string, f func(m []string) string) string {
	return re.ReplaceAllStringFunc(s, func(all string) string { return f(re.FindStringSubmatch(all)) })
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// SpellPolish writes dates, times, money, percentages and plain numbers as words. Versions (1.2.3),
// codes (T-0294) and anything glued to letters stay as they are.
func SpellPolish(s string) string {
	s = sub(rePlGroup, s, func(m []string) string {
		return m[1] + strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return r
			}
			return -1
		}, m[2])
	})
	s = sub(rePlDate, s, func(m []string) string {
		out := plOrdinal(atoi(m[1]), "ego") + " " + m[2]
		if m[3] != "" {
			out += " " + plYear(atoi(m[3]))
		}
		return out
	})
	s = sub(rePlYear, s, func(m []string) string {
		out := plYear(atoi(m[1])) + " roku" + m[3]
		if m[2] == "r." && m[3] == "" { // the dot also ends the sentence
			out += "."
		}
		return out
	})
	s = sub(rePlTime, s, func(m []string) string {
		end := "ej"
		if m[1] == "" {
			end = "a"
		}
		h, min := atoi(m[2]), atoi(m[3])
		out := m[1] + plOrdinal(h, end)
		if min > 0 && min < 10 {
			out += " zero"
		}
		if min > 0 {
			out += " " + plCardinal(min)
		}
		return out
	})
	s = sub(rePlMoney, s, func(m []string) string {
		w, ok := plDecimal(m[1], "")
		if !ok {
			return m[0]
		}
		n := atoi(m[1])
		out := w + " " + plForm(n, "złoty", "złote", "złotych")
		if g := atoi(m[2]); g > 0 {
			out += " " + plCardinal(g) + " " + plForm(g, "grosz", "grosze", "groszy")
		}
		return out + m[3]
	})
	s = sub(rePlPct, s, func(m []string) string {
		if w, ok := plDecimal(m[1], m[2]); ok {
			return w + " procent"
		}
		return m[0]
	})
	num := func(m []string) string {
		if w, ok := plDecimal(m[2], m[3]); ok && (len(m[2]) == 1 || m[2][0] != '0') {
			return m[1] + w + m[4]
		}
		return m[0]
	}
	return sub(rePlNum, sub(rePlNum, s, num), num) // twice: neighbours share the space between them
}
