package plan

import "math"

// Learned replaces the constant B5 by a belief about the 5h burn per
// agent-minute that every check corrects (gamma-Poisson with forgetting). The
// cap it gives is the largest pool whose burn until the next check stays under
// Pause5 with probability Quantile. A second loop checks that promise: each
// burn above its forecast raises Margin, each one below lowers it a little, so
// misses settle near 1-Quantile even when the burn is not Poisson (bursts that
// hit all agents at once).
//
// Port of budget.BurnForecast in Szmelc-INC/Research
// (Cybernetics/algorithms/cybernetics/budget.py, notes/forecasting.md).
type Learned struct {
	A      float64 `json:"a"`      // burn seen, in packets of Unit
	B      float64 `json:"b"`      // agent-minutes seen
	Margin float64 `json:"margin"` // log of the factor on the forecast
}

// Parameters of the simulated experiment the port comes from.
const (
	Quantile  = 0.95
	keep      = 0.8  // weight of the old evidence after a check
	priorMins = 60.0 // agent-minutes the constant B5 is worth at the start
	unit      = 0.01 // burn packet: 1% of the 5h window
	gain      = 0.5  // of the calibration loop
)

// NewLearned starts from the constant burn b5.
func NewLearned(b5 float64) Learned { return Learned{A: b5 / unit * priorMins, B: priorMins} }

// Mean is the expected burn of that many agent-minutes.
func (l Learned) Mean(agentMin float64) float64 { return unit * l.A / l.B * agentMin }

// Upper is the burn that agentMin exceeds with probability 1-Quantile only.
func (l Learned) Upper(agentMin float64) float64 {
	return math.Exp(l.Margin) * unit * float64(negBinQuantile(l.A, l.B, agentMin, Quantile))
}

// Observe corrects the belief with one check. An idle pool says nothing about
// the burn per agent, so no agent-minutes change nothing.
func (l *Learned) Observe(agentMin, spent float64) {
	if agentMin <= 0 {
		return
	}
	miss := 0.0
	if spent > l.Upper(agentMin) {
		miss = 1
	}
	l.Margin = math.Max(0, l.Margin+gain*(miss-(1-Quantile)))
	l.A = keep*l.A + spent/unit
	l.B = keep*l.B + agentMin
}

// N5 is the cap for the 5h window, the counterpart of Consts.N5. A fresh window
// always gets one agent: a pool that scared itself to zero burns nothing and
// would never learn otherwise.
func (l Learned) N5(u5, minTo5h float64, c Consts) int {
	for n := c.NMax; n > 0; n-- {
		if u5+l.Upper(float64(n)*c.horizon(minTo5h)) <= c.Pause5 {
			return n
		}
	}
	if u5 < 0.01 {
		return 1
	}
	return 0
}

// negBinQuantile is the tau quantile of N ~ Poisson(exposure*rate) with
// rate ~ Gamma(a, b): mean m = a*exposure/b, variance m*(1+exposure/b).
func negBinQuantile(a, b, exposure, tau float64) int {
	p := exposure / (b + exposure)
	mean := a * exposure / b
	top := int(mean + 12*math.Sqrt(mean*(1+exposure/b)) + 30)
	logp := a * math.Log1p(-p)
	cum := math.Exp(logp)
	n := 0
	for ; cum < tau && n < top; n++ {
		logp += math.Log((float64(n)+a)/float64(n+1)) + math.Log(p)
		cum += math.Exp(logp)
	}
	return n
}
