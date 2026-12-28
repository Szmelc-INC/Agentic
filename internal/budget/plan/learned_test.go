package plan

import (
	"math"
	"testing"
)

// Golden values come from the Python original (BurnForecast(gain=0.5)).
func TestNegBinQuantile(t *testing.T) {
	for _, c := range []struct {
		a, b, e float64
		want    int
	}{{25.8, 60, 15, 11}, {25.8, 60, 120, 73}, {0.3, 60, 45, 1}, {400, 100, 30, 141}, {1e-6, 75, 15, 0}} {
		if got := negBinQuantile(c.a, c.b, c.e, Quantile); got != c.want {
			t.Errorf("q95(%v, %v, %v) = %d, want %d", c.a, c.b, c.e, got, c.want)
		}
	}
}

func TestLearnedMatchesOriginal(t *testing.T) {
	c := Defaults()
	l := NewLearned(c.B5)
	for i, s := range []struct {
		min, spent, a, b, margin float64
		n1, n6                   int // caps at u5 = 0.1 and 0.6
		upper                    float64
	}{
		{15, .05, 25.64, 63, 0, 8, 3, 0.2},
		{30, .40, 60.512, 80.4, 0.475, 3, 1, 0.514564543},
		{0, .02, 60.512, 80.4, 0.475, 3, 1, 0.514564543},
		{45, .10, 58.4096, 109.32, 0.45, 4, 1, 0.376394925},
		{15, 0, 46.72768, 102.456, 0.425, 5, 1, 0.321213988},
		{30, .5, 87.382144, 111.9648, 0.9, 1, 0, 0.811669027},
	} {
		l.Observe(s.min, s.spent)
		for _, v := range [][2]float64{{l.A, s.a}, {l.B, s.b}, {l.Margin, s.margin}, {l.Upper(30), s.upper}} {
			if math.Abs(v[0]-v[1]) > 1e-8 {
				t.Errorf("step %d: got %v, want %v (%+v)", i, v[0], v[1], l)
			}
		}
		if a, b := l.N5(.1, 300, c), l.N5(.6, 300, c); a != s.n1 || b != s.n6 {
			t.Errorf("step %d: caps %d %d, want %d %d", i, a, b, s.n1, s.n6)
		}
	}
}

func TestLearnedProbesFreshWindow(t *testing.T) {
	l := NewLearned(0.0043)
	l.Margin = 10
	if a, b := l.N5(0, 300, Defaults()), l.N5(.3, 300, Defaults()); a != 1 || b != 0 {
		t.Errorf("caps %d %d, want 1 0", a, b)
	}
}
