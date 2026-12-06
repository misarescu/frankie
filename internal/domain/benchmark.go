package domain

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Better says which direction of a metric is an improvement.
type Better string

// Directions of improvement.
const (
	BetterLower  Better = "lower"
	BetterHigher Better = "higher"
)

// Valid reports whether b is a known direction.
func (b Better) Valid() bool { return b == BetterLower || b == BetterHigher }

// BenchmarkAlpha is the significance level of a benchmark comparison: a change
// is kept only when the one-sided p-value is below it (M21, D272).
const BenchmarkAlpha = 0.05

// MetricPrefix starts a line a benchmark suite prints to report a measurement:
// `METRIC <name> <value> [unit]` (M21, D272).
const MetricPrefix = "METRIC"

// Metric is one measurement a suite printed.
type Metric struct {
	Name  string
	Value float64
	Unit  string
}

// ParseMetricLine reads a `METRIC <name> <value> [unit]` line. ok is false for
// any other line, and for a value that is not a finite number.
func ParseMetricLine(line string) (m Metric, ok bool) {
	f := strings.Fields(line)
	if len(f) < 3 || len(f) > 4 || f[0] != MetricPrefix {
		return Metric{}, false
	}
	v, err := strconv.ParseFloat(f[2], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return Metric{}, false
	}
	m = Metric{Name: f[1], Value: v}
	if len(f) == 4 {
		m.Unit = f[3]
	}
	return m, true
}

// BenchmarkVerdict is how a change's samples compare with its base's.
type BenchmarkVerdict struct {
	BaseMedian float64 `json:"baseMedian"`
	HeadMedian float64 `json:"headMedian"`
	// Gain is the improvement of the head's median over the base's, in percent
	// of the base's: positive when the head is better in the metric's direction.
	Gain float64 `json:"gain"`
	// P is the one-sided Mann-Whitney U p-value that the head is better than
	// the base by chance alone.
	P float64 `json:"p"`
	// Keep: the gain reaches the minimum and is significant (P < BenchmarkAlpha).
	Keep bool `json:"keep"`
	// Reason says why the change is kept or not, with the numbers.
	Reason string `json:"reason"`
}

// CompareSamples decides whether the head's samples are better than the base's
// past noise (M21, D272, reused by the density measurements, D277). The gain is
// the improvement of the head's median over the base's median in percent of the
// base's, taken in the direction better names; significance is a one-sided
// Mann-Whitney U test that the head is better than the base: exact for samples
// of up to 25 each without ties, else a normal approximation with a tie
// correction. The change is kept when gain >= minGain (percent) and p <
// BenchmarkAlpha. It is pure; every number it returns is finite.
func CompareSamples(base, head []float64, better Better, minGain float64) BenchmarkVerdict {
	if len(base) == 0 || len(head) == 0 {
		return BenchmarkVerdict{P: 1, Reason: fmt.Sprintf("no comparison: %d base samples, %d head samples", len(base), len(head))}
	}
	v := BenchmarkVerdict{BaseMedian: Median(base), HeadMedian: Median(head), P: 1}
	diff := v.BaseMedian - v.HeadMedian
	if better == BetterHigher {
		diff = -diff
	}
	if v.BaseMedian != 0 {
		v.Gain = diff / math.Abs(v.BaseMedian) * 100
	}
	v.P = mannWhitneyBetter(base, head, better)
	switch {
	case v.BaseMedian == 0:
		v.Reason = "the base's median is 0, so a gain in percent is undefined"
	case v.Gain < minGain:
		v.Reason = fmt.Sprintf("gain %.2f%% is below the minimum %.2f%%", v.Gain, minGain)
	case v.P >= BenchmarkAlpha:
		v.Reason = fmt.Sprintf("gain %.2f%% is within noise (p = %.4f, not below %.2f)", v.Gain, v.P, BenchmarkAlpha)
	default:
		v.Keep = true
		v.Reason = fmt.Sprintf("gain %.2f%% is past noise (p = %.4f)", v.Gain, v.P)
	}
	return v
}

// Median is the middle value of xs, the mean of the two middle ones for an even
// count; 0 for none.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// exactLimit bounds the samples per side for which the exact distribution is
// computed.
const exactLimit = 25

// mannWhitneyBetter is the one-sided p-value that head is better than base.
func mannWhitneyBetter(base, head []float64, better Better) float64 {
	n, m := len(head), len(base)
	// u counts the pairs (h, b) where the head is better, a tie as half.
	var u float64
	ties := false
	for _, h := range head {
		for _, b := range base {
			switch {
			case h == b:
				u += 0.5
				ties = true
			case (better == BetterHigher) == (h > b):
				u++
			}
		}
	}
	if !ties && n <= exactLimit && m <= exactLimit {
		return exactUpperTail(n, m, int(u))
	}
	return normalUpperTail(base, head, u)
}

// exactUpperTail is P(U >= u) for the Mann-Whitney statistic of n and m samples
// without ties, from the exact distribution of U.
func exactUpperTail(n, m, u int) float64 {
	// dist[i][j][k] is P(U = k) for i and j samples: the largest of the i+j is
	// the first sample's (then it beats all j others) or the second's.
	dist := make([][][]float64, n+1)
	for i := range dist {
		dist[i] = make([][]float64, m+1)
		for j := range dist[i] {
			d := make([]float64, i*j+1)
			switch {
			case i == 0 || j == 0:
				d[0] = 1
			default:
				pi, pj := float64(i)/float64(i+j), float64(j)/float64(i+j)
				for k := range d {
					if k >= j {
						d[k] += pi * dist[i-1][j][k-j]
					}
					if k < len(dist[i][j-1]) {
						d[k] += pj * dist[i][j-1][k]
					}
				}
			}
			dist[i][j] = d
		}
	}
	var p float64
	for k := u; k <= n*m; k++ {
		p += dist[n][m][k]
	}
	return min(max(p, 0), 1)
}

// normalUpperTail is P(U >= u) from the normal approximation of the
// Mann-Whitney statistic with a tie correction and a continuity correction.
func normalUpperTail(base, head []float64, u float64) float64 {
	n, m := float64(len(head)), float64(len(base))
	total := n + m
	all := append(slices.Clone(base), head...)
	slices.Sort(all)
	var tieTerm float64
	for i := 0; i < len(all); {
		j := i
		for j < len(all) && all[j] == all[i] {
			j++
		}
		t := float64(j - i)
		tieTerm += t*t*t - t
		i = j
	}
	variance := n * m / 12 * (total + 1 - tieTerm/(total*(total-1)))
	if variance <= 0 {
		return 1
	}
	z := (u - n*m/2 - 0.5) / math.Sqrt(variance)
	return min(max(0.5*math.Erfc(z/math.Sqrt2), 0), 1)
}

// BenchmarkDetails is the Details of a benchmark gate result (M21, D272): the
// samples of the base and of the head, in the order each was taken, and how
// they compare.
type BenchmarkDetails struct {
	Suite  string `json:"suite"`
	Metric string `json:"metric,omitempty"`
	Unit   string `json:"unit,omitempty"`
	Better Better `json:"better"`
	// MinGain is the gate's minimum gain, in percent.
	MinGain float64   `json:"minGain"`
	Runs    int       `json:"runs"`
	BaseSHA string    `json:"baseSha,omitempty"`
	HeadSHA string    `json:"headSha,omitempty"`
	Base    []float64 `json:"base,omitempty"`
	Head    []float64 `json:"head,omitempty"`
	BenchmarkVerdict
	Image string `json:"image,omitempty"`
	// Error says why the gate could not compare: the suite failed on a side, printed
	// no metric, or the pod could not run it. Inconclusive: the fault is not the
	// head's (the base failed, or the suite prints nothing on either side).
	Error        string `json:"error,omitempty"`
	Inconclusive bool   `json:"inconclusive,omitempty"`
	// LogTail is the end of the failing run's output, when one failed.
	LogTail string `json:"logTail,omitempty"`
}

// Passed reports whether the comparison ran and the change is kept.
func (d BenchmarkDetails) Passed() bool { return d.Error == "" && d.Keep }
