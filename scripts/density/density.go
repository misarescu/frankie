// Command density measures how fast and how densely agent steps run (M21,
// D221 (3), D277): startup phases per step and the peak of concurrent agent
// steps per node, from the control plane's step metrics, and compares two
// measurements by the same rule a benchmark gate keeps a change (D272).
//
//	density measure --url URL --token-file F --project P --since T --until T [--out A.json]
//	density compare --before A.json --after B.json
package main

import (
	"slices"
	"sort"
	"time"

	"github.com/misarescu/frankie/internal/domain"
)

// Step is one agent step as GET /api/metrics/steps returns it.
type Step struct {
	StepRunID       string     `json:"stepRunId"`
	IssueKey        string     `json:"issueKey"`
	Role            string     `json:"role"`
	Node            string     `json:"node"`
	CreatedAt       time.Time  `json:"createdAt"`
	PodCreatedAt    *time.Time `json:"podCreatedAt"`
	PodScheduledAt  *time.Time `json:"podScheduledAt"`
	PodReadyAt      *time.Time `json:"podReadyAt"`
	FirstOutputAt   *time.Time `json:"firstOutputAt"`
	FinishedAt      *time.Time `json:"finishedAt"`
	PeakMemoryBytes *int64     `json:"peakMemoryBytes"`
	CPUSeconds      *float64   `json:"cpuSeconds"`
}

// Phase names, in the order a step passes through them.
const (
	PhaseQueue    = "queue"        // pod created - step created
	PhaseSchedule = "schedule"     // scheduled - pod created (scale-up)
	PhaseBoot     = "boot"         // ready - scheduled (image pull, Kata boot, start)
	PhaseFirst    = "first-output" // first output - ready
	PhaseTotal    = "total"        // first output - step created
)

// Phases lists the phase names in order.
var Phases = []string{PhaseQueue, PhaseSchedule, PhaseBoot, PhaseFirst, PhaseTotal}

func seconds(from time.Time, to *time.Time) (float64, bool) {
	if to == nil || from.IsZero() || to.Before(from) {
		return 0, false
	}
	return to.Sub(from).Seconds(), true
}

func since(from, to *time.Time) (float64, bool) {
	if from == nil {
		return 0, false
	}
	return seconds(*from, to)
}

// PhaseSeconds is the duration of each phase of s that its timestamps allow; a
// phase with a missing or backwards timestamp is left out.
func PhaseSeconds(s Step) map[string]float64 {
	out := map[string]float64{}
	if v, ok := seconds(s.CreatedAt, s.PodCreatedAt); ok {
		out[PhaseQueue] = v
	}
	if v, ok := since(s.PodCreatedAt, s.PodScheduledAt); ok {
		out[PhaseSchedule] = v
	}
	if v, ok := since(s.PodScheduledAt, s.PodReadyAt); ok {
		out[PhaseBoot] = v
	}
	if v, ok := since(s.PodReadyAt, s.FirstOutputAt); ok {
		out[PhaseFirst] = v
	}
	if v, ok := seconds(s.CreatedAt, s.FirstOutputAt); ok {
		out[PhaseTotal] = v
	}
	return out
}

// Samples collects each phase's durations over steps.
func Samples(steps []Step) map[string][]float64 {
	out := map[string][]float64{}
	for _, s := range steps {
		for p, v := range PhaseSeconds(s) {
			out[p] = append(out[p], v)
		}
	}
	return out
}

// Percentile is the p-th percentile (0..1) of xs by linear interpolation; 0 for
// none.
func Percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	if len(s) == 1 {
		return s[0]
	}
	pos := p * float64(len(s)-1)
	lo := int(pos)
	if lo >= len(s)-1 {
		return s[len(s)-1]
	}
	return s[lo] + (pos-float64(lo))*(s[lo+1]-s[lo])
}

// PeakPerNode is the largest number of agent steps that held a node at once,
// per node: a step holds its node from its pod's readiness to its end. A step
// without a node, a ready time or an end is left out; one that ends where
// another starts does not overlap it.
func PeakPerNode(steps []Step) map[string]int {
	type edge struct {
		at    time.Time
		delta int
	}
	edges := map[string][]edge{}
	for _, s := range steps {
		if s.Node == "" || s.PodReadyAt == nil || s.FinishedAt == nil || s.FinishedAt.Before(*s.PodReadyAt) {
			continue
		}
		edges[s.Node] = append(edges[s.Node], edge{*s.PodReadyAt, 1}, edge{*s.FinishedAt, -1})
	}
	peak := map[string]int{}
	for node, es := range edges {
		sort.SliceStable(es, func(i, j int) bool {
			if !es[i].at.Equal(es[j].at) {
				return es[i].at.Before(es[j].at)
			}
			return es[i].delta < es[j].delta // ends before starts at a tie
		})
		cur := 0
		for _, e := range es {
			cur += e.delta
			peak[node] = max(peak[node], cur)
		}
	}
	return peak
}

// PhaseRow is a phase's summary.
type PhaseRow struct {
	Phase  string
	N      int
	Median float64
	P90    float64
}

// Summary is the per-phase medians and p90 over steps, in phase order.
func Summary(steps []Step) []PhaseRow {
	samples := Samples(steps)
	var rows []PhaseRow
	for _, p := range Phases {
		xs := samples[p]
		rows = append(rows, PhaseRow{Phase: p, N: len(xs), Median: domain.Median(xs), P90: Percentile(xs, 0.9)})
	}
	return rows
}

// MinGainPercent is the smallest median gain a density change must show to be
// kept (D221 (3)).
const MinGainPercent = 5

// PhaseVerdict is one phase's comparison.
type PhaseVerdict struct {
	Phase string
	Base  int
	Head  int
	domain.BenchmarkVerdict
}

// ComparePhases compares every phase of after against before, lower being
// better.
func ComparePhases(before, after []Step) []PhaseVerdict {
	b, a := Samples(before), Samples(after)
	var out []PhaseVerdict
	for _, p := range Phases {
		out = append(out, PhaseVerdict{
			Phase: p, Base: len(b[p]), Head: len(a[p]),
			BenchmarkVerdict: domain.CompareSamples(b[p], a[p], domain.BetterLower, MinGainPercent),
		})
	}
	return out
}

// MaxPeak is the largest value of a peak map and its node.
func MaxPeak(m map[string]int) (node string, n int) {
	for k, v := range m {
		if v > n || (v == n && k < node) {
			node, n = k, v
		}
	}
	return node, n
}
