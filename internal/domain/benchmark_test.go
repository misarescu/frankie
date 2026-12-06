package domain

import (
	"encoding/json"
	"math"
	"testing"
)

func TestParseMetricLineM21(t *testing.T) {
	tests := []struct {
		line string
		want Metric
		ok   bool
	}{
		{"METRIC latency 12.5 ms", Metric{"latency", 12.5, "ms"}, true},
		{"METRIC allocs 300", Metric{"allocs", 300, ""}, true},
		{"  METRIC  rps   1e3  req/s ", Metric{"rps", 1000, "req/s"}, true},
		{"METRIC latency", Metric{}, false},
		{"METRIC latency fast ms", Metric{}, false},
		{"METRIC latency NaN ms", Metric{}, false},
		{"METRIC latency Inf", Metric{}, false},
		{"METRIC a 1 ms extra", Metric{}, false},
		{"metric latency 1 ms", Metric{}, false},
		{"result METRIC latency 1 ms", Metric{}, false},
		{"", Metric{}, false},
	}
	for _, tt := range tests {
		got, ok := ParseMetricLine(tt.line)
		if ok != tt.ok || got != tt.want {
			t.Errorf("ParseMetricLine(%q) = %v, %v; want %v, %v", tt.line, got, ok, tt.want, tt.ok)
		}
	}
}

func TestMedianM21(t *testing.T) {
	tests := []struct {
		xs   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{4}, 4},
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
	}
	for _, tt := range tests {
		if got := Median(tt.xs); got != tt.want {
			t.Errorf("Median(%v) = %v, want %v", tt.xs, got, tt.want)
		}
	}
}

func TestCompareSamplesM21(t *testing.T) {
	tests := []struct {
		name     string
		base     []float64
		head     []float64
		better   Better
		minGain  float64
		keep     bool
		gain     float64 // checked when keep or when non-zero
		pLess    float64 // p must be below this (1 for no check)
		pAtLeast float64
	}{
		{
			name: "clear gain, lower is better",
			base: []float64{100, 101, 99, 100, 102, 98}, head: []float64{80, 81, 79, 80, 82, 78},
			better: BetterLower, minGain: 2, keep: true, gain: 20, pLess: 0.01,
		},
		{
			name: "clear gain, higher is better",
			base: []float64{100, 101, 99, 100, 102, 98}, head: []float64{120, 121, 119, 120, 122, 118},
			better: BetterHigher, minGain: 5, keep: true, gain: 20, pLess: 0.01,
		},
		{
			name: "a regression is not kept",
			base: []float64{80, 81, 79, 80, 82, 78}, head: []float64{100, 101, 99, 100, 102, 98},
			better: BetterLower, minGain: 0, keep: false, gain: -25, pAtLeast: 0.9,
		},
		{
			name: "higher is better and the head is lower",
			base: []float64{100, 101, 99, 100, 102, 98}, head: []float64{80, 81, 79, 80, 82, 78},
			better: BetterHigher, minGain: 0, keep: false, gain: -20, pAtLeast: 0.9,
		},
		{
			name: "overlapping samples are noise",
			base: []float64{10, 12, 9, 11, 13, 10}, head: []float64{10, 11, 9, 12, 12, 10},
			better: BetterLower, minGain: 0, keep: false, pAtLeast: 0.2,
		},
		{
			name: "significant but under the minimum gain",
			base: []float64{100, 101, 99, 100, 102, 98}, head: []float64{98, 99, 97, 98, 100, 96},
			better: BetterLower, minGain: 5, keep: false, gain: 2, pLess: 0.05,
		},
		{
			name: "past the minimum gain but with outliers that make it noise",
			base: []float64{100, 100, 100, 100, 100, 100}, head: []float64{50, 150, 60, 140, 70, 130},
			better: BetterLower, minGain: 2, keep: false, pAtLeast: 0.05,
		},
		{
			name: "ties use the normal approximation",
			base: []float64{10, 10, 10, 10, 10, 10, 10, 10}, head: []float64{8, 8, 8, 8, 9, 9, 9, 9},
			better: BetterLower, minGain: 2, keep: true, gain: 15, pLess: 0.01,
		},
		{
			name: "all samples equal",
			base: []float64{5, 5, 5, 5, 5, 5}, head: []float64{5, 5, 5, 5, 5, 5},
			better: BetterLower, minGain: 0, keep: false, gain: 0, pAtLeast: 0.5,
		},
		{
			name: "large samples use the normal approximation",
			base: seq(100, 1, 40), head: seq(90, 1, 40),
			better: BetterLower, minGain: 2, keep: true, pLess: 0.001,
		},
		{
			name: "a base median of zero has no percent gain",
			base: []float64{0, 0, 0, 0, 0, 0}, head: []float64{0, 0, 0, 0, 0, 0},
			better: BetterLower, minGain: 0, keep: false, gain: 0, pAtLeast: 0.5,
		},
		{
			name: "no samples",
			base: nil, head: []float64{1}, better: BetterLower, keep: false, pAtLeast: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := CompareSamples(tt.base, tt.head, tt.better, tt.minGain)
			if v.Keep != tt.keep {
				t.Errorf("Keep = %v, want %v (%+v)", v.Keep, tt.keep, v)
			}
			if tt.gain != 0 && math.Abs(v.Gain-tt.gain) > 0.5 {
				t.Errorf("Gain = %.2f, want about %.2f", v.Gain, tt.gain)
			}
			if tt.pLess != 0 && v.P >= tt.pLess {
				t.Errorf("P = %v, want below %v", v.P, tt.pLess)
			}
			if v.P < tt.pAtLeast {
				t.Errorf("P = %v, want at least %v", v.P, tt.pAtLeast)
			}
			if v.Reason == "" {
				t.Error("Reason is empty")
			}
			if _, err := json.Marshal(v); err != nil {
				t.Errorf("verdict is not JSON: %v", err)
			}
		})
	}
}

// seq is n values from start, step apart, with a deterministic wobble.
func seq(start, step float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = start + step*float64(i%7) + float64(i)*0.001
	}
	return out
}

// The exact distribution: with n = m = 3 and a complete separation the
// smallest possible one-sided p is 1/C(6,3) = 0.05, which is not below the
// level, so three runs a side can never keep a change; four can (1/70).
func TestCompareSamplesSmallestPM21(t *testing.T) {
	v3 := CompareSamples([]float64{10, 11, 12}, []float64{1, 2, 3}, BetterLower, 0)
	if math.Abs(v3.P-0.05) > 1e-9 || v3.Keep {
		t.Errorf("3 vs 3 separated: P = %v, Keep = %v; want 0.05 and not kept", v3.P, v3.Keep)
	}
	v4 := CompareSamples([]float64{10, 11, 12, 13}, []float64{1, 2, 3, 4}, BetterLower, 0)
	if math.Abs(v4.P-1.0/70) > 1e-9 || !v4.Keep {
		t.Errorf("4 vs 4 separated: P = %v, Keep = %v; want 1/70 and kept", v4.P, v4.Keep)
	}
	v6 := CompareSamples([]float64{10, 11, 12, 13, 14, 15}, []float64{1, 2, 3, 4, 5, 6}, BetterLower, 0)
	if math.Abs(v6.P-1.0/924) > 1e-9 {
		t.Errorf("6 vs 6 separated: P = %v, want 1/924", v6.P)
	}
}

// The exact distribution of U sums to 1 and is symmetric: a known value.
func TestExactUpperTailM21(t *testing.T) {
	if got := exactUpperTail(5, 7, 0); math.Abs(got-1) > 1e-9 {
		t.Errorf("P(U >= 0) = %v, want 1", got)
	}
	if got := exactUpperTail(5, 7, 35); math.Abs(got-1.0/792) > 1e-12 {
		t.Errorf("P(U >= 35) = %v, want 1/792", got)
	}
	// 3 vs 2: U in 0..6 with counts 1 1 2 2 2 1 1 over 10 arrangements.
	if got := exactUpperTail(3, 2, 4); math.Abs(got-0.4) > 1e-12 {
		t.Errorf("P(U >= 4) for 3 vs 2 = %v, want 0.4", got)
	}
}

// The normal approximation agrees with the exact test where both apply.
func TestNormalTracksExactM21(t *testing.T) {
	base := []float64{10.1, 10.4, 9.8, 10.9, 10.2, 10.7, 10.3, 11.0}
	head := []float64{9.7, 10.0, 9.9, 10.6, 9.5, 10.5, 9.6, 10.8}
	exact := mannWhitneyBetter(base, head, BetterLower)
	var u float64
	for _, h := range head {
		for _, b := range base {
			if h < b {
				u++
			}
		}
	}
	approx := normalUpperTail(base, head, u)
	if math.Abs(exact-approx) > 0.03 {
		t.Errorf("exact %.4f and normal %.4f differ by more than 0.03", exact, approx)
	}
}
