package main

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func at(sec float64) *time.Time {
	v := t0.Add(time.Duration(sec * float64(time.Second)))
	return &v
}

// M21, D277: the phases are the differences of consecutive timestamps; a phase
// with a missing or backwards timestamp is left out.
func TestPhaseSeconds_M21(t *testing.T) {
	s := Step{CreatedAt: t0, PodCreatedAt: at(2), PodScheduledAt: at(32), PodReadyAt: at(50), FirstOutputAt: at(53)}
	got := PhaseSeconds(s)
	want := map[string]float64{PhaseQueue: 2, PhaseSchedule: 30, PhaseBoot: 18, PhaseFirst: 3, PhaseTotal: 53}
	for p, w := range want {
		if math.Abs(got[p]-w) > 1e-9 {
			t.Errorf("%s = %v, want %v", p, got[p], w)
		}
	}
	partial := PhaseSeconds(Step{CreatedAt: t0, PodCreatedAt: at(1), PodScheduledAt: at(0.5)})
	if _, ok := partial[PhaseSchedule]; ok {
		t.Error("a backwards phase must be dropped")
	}
	if _, ok := partial[PhaseBoot]; ok {
		t.Error("a phase without its end must be dropped")
	}
}

func TestPercentile_M21(t *testing.T) {
	xs := []float64{5, 1, 3, 2, 4}
	for _, c := range []struct{ p, want float64 }{{0, 1}, {0.5, 3}, {0.9, 4.6}, {1, 5}} {
		if got := Percentile(xs, c.p); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("p%v = %v, want %v", c.p, got, c.want)
		}
	}
	if Percentile(nil, 0.9) != 0 {
		t.Error("no samples must give 0")
	}
}

// M21, D277: concurrency per node is the overlap of [ready, finished]; steps
// that touch end to start do not overlap.
func TestPeakPerNode_M21(t *testing.T) {
	step := func(node string, ready, done float64) Step {
		return Step{Node: node, PodReadyAt: at(ready), FinishedAt: at(done)}
	}
	got := PeakPerNode([]Step{
		step("a", 0, 10), step("a", 5, 15), step("a", 8, 9), step("a", 15, 20),
		step("b", 0, 5), step("b", 5, 10),
		{Node: "c", PodReadyAt: at(0)},                    // still running: left out
		{PodReadyAt: at(0), FinishedAt: at(1)},            // no node: left out
		{Node: "d", PodReadyAt: at(5), FinishedAt: at(1)}, // backwards: left out
	})
	if got["a"] != 3 || got["b"] != 1 {
		t.Errorf("peaks = %v, want a 3 and b 1", got)
	}
	if _, ok := got["c"]; ok {
		t.Error("an unfinished step must not count")
	}
	if _, ok := got["d"]; ok {
		t.Error("a backwards step must not count")
	}
	if n, v := MaxPeak(got); n != "a" || v != 3 {
		t.Errorf("MaxPeak = %s %d", n, v)
	}
}

// M21, D221 (3): a change is kept only when it beats noise.
func TestComparePhases_M21(t *testing.T) {
	var before, after []Step
	for i := range 12 {
		j := float64(i) * 0.3
		before = append(before, Step{CreatedAt: t0, PodCreatedAt: at(1), PodScheduledAt: at(31 + j), PodReadyAt: at(60 + j)})
		after = append(after, Step{CreatedAt: t0, PodCreatedAt: at(1), PodScheduledAt: at(31 + j), PodReadyAt: at(40 + j)})
	}
	by := map[string]PhaseVerdict{}
	for _, v := range ComparePhases(before, after) {
		by[v.Phase] = v
	}
	if !by[PhaseBoot].Keep {
		t.Errorf("boot fell from 29 s to 9 s and must be kept: %+v", by[PhaseBoot])
	}
	if by[PhaseSchedule].Keep {
		t.Errorf("schedule did not change and must not be kept: %+v", by[PhaseSchedule])
	}
	if by[PhaseFirst].Base != 0 || by[PhaseFirst].Keep {
		t.Errorf("a phase without samples must not be kept: %+v", by[PhaseFirst])
	}
}
