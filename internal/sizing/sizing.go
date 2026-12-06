// Package sizing is how big an agent pod is per role (M21, D276): the sizes a
// project sets, the platform's cap on them, and the sizes suggested from what
// recent steps used. Quantities are Kubernetes quantity strings ("500m",
// "3Gi") so a size is stored and snapshotted as written.
package sizing

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
)

// Size is an agent pod's CPU request and limit and its memory limit (memory is
// requested at its limit, D77). The JSON form is part of run snapshots.
type Size struct {
	CPURequest string `json:"cpuRequest"`
	CPULimit   string `json:"cpuLimit"`
	Memory     string `json:"memory"`
}

// Cap is the most CPU and memory a pod may have: the platform's
// podResources.max.
type Cap struct {
	CPU    resource.Quantity
	Memory resource.Quantity
}

// IsZero reports whether no cap is set.
func (c Cap) IsZero() bool { return c.CPU.IsZero() && c.Memory.IsZero() }

// Parsed is a Size as quantities.
type Parsed struct {
	CPURequest, CPULimit, Memory resource.Quantity
}

// Parse reads and checks a size: every quantity positive, the request at most
// the limit, and (when c is set) the limit and memory at most the cap.
func (s Size) Parse(c Cap) (Parsed, error) {
	p, err := s.parse()
	if err != nil {
		return Parsed{}, err
	}
	var errs []error
	if !c.CPU.IsZero() && p.CPULimit.Cmp(c.CPU) > 0 {
		errs = append(errs, fmt.Errorf("cpuLimit %s is above the platform's cap %s", p.CPULimit.String(), c.CPU.String()))
	}
	if !c.Memory.IsZero() && p.Memory.Cmp(c.Memory) > 0 {
		errs = append(errs, fmt.Errorf("memory %s is above the platform's cap %s", p.Memory.String(), c.Memory.String()))
	}
	if err := errors.Join(errs...); err != nil {
		return Parsed{}, err
	}
	return p, nil
}

func (s Size) parse() (Parsed, error) {
	var out Parsed
	var errs []error
	for _, f := range []struct {
		name, raw string
		dst       *resource.Quantity
	}{{"cpuRequest", s.CPURequest, &out.CPURequest}, {"cpuLimit", s.CPULimit, &out.CPULimit}, {"memory", s.Memory, &out.Memory}} {
		q, err := resource.ParseQuantity(strings.TrimSpace(f.raw))
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s %q is not a quantity", f.name, f.raw))
		case q.Sign() <= 0:
			errs = append(errs, fmt.Errorf("%s must be positive", f.name))
		default:
			*f.dst = q
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Parsed{}, err
	}
	if out.CPURequest.Cmp(out.CPULimit) > 0 {
		return Parsed{}, fmt.Errorf("cpuRequest %s is above cpuLimit %s", out.CPURequest.String(), out.CPULimit.String())
	}
	return out, nil
}

// Clamp is the size held to the cap, for a cap lowered since the size was
// saved: the limit and memory come down to it and the request follows the
// limit. A size that does not parse is returned as it is with false.
func (s Size) Clamp(c Cap) (Size, bool) {
	p, err := s.parse()
	if err != nil {
		return s, false
	}
	if !c.CPU.IsZero() && p.CPULimit.Cmp(c.CPU) > 0 {
		p.CPULimit = c.CPU
	}
	if p.CPURequest.Cmp(p.CPULimit) > 0 {
		p.CPURequest = p.CPULimit
	}
	if !c.Memory.IsZero() && p.Memory.Cmp(c.Memory) > 0 {
		p.Memory = c.Memory
	}
	return Size{CPURequest: p.CPURequest.String(), CPULimit: p.CPULimit.String(), Memory: p.Memory.String()}, true
}

// Sample is what one finished agent step used, as the runner measured it.
type Sample struct {
	PeakMemoryBytes int64
	CPUSeconds      float64
	PeakMillicores  int
	Duration        time.Duration
}

// The suggestion rules (D276).
const (
	// MinSamples is how many steps a role needs before a size is suggested.
	MinSamples = 5
	// MemoryHeadroom is the factor over the p95 peak memory.
	MemoryHeadroom = 1.25

	memoryStep    = int64(256) << 20
	memoryMin     = int64(512) << 20
	cpuRequestMin = 100
	cpuRequestStp = 100
	cpuLimitStep  = 500
)

// Suggest is the size recent steps of a role call for: memory is the p95 peak
// times 1.25, rounded up to 256Mi (at least 512Mi); the CPU request is the
// median of the steps' average cores (CPU seconds over duration) rounded up to
// 100m; the CPU limit is the p95 peak cores rounded up to 500m. All are held to
// the cap, and the request never exceeds the limit. It counts the steps with
// every reading; with fewer than MinSamples it reports false.
func Suggest(samples []Sample, c Cap) (Size, bool) {
	var mem, avg, peak []float64
	for _, s := range samples {
		if s.PeakMemoryBytes <= 0 || s.Duration <= 0 || s.CPUSeconds < 0 || s.PeakMillicores < 0 {
			continue
		}
		mem = append(mem, float64(s.PeakMemoryBytes))
		avg = append(avg, s.CPUSeconds/s.Duration.Seconds()*1000)
		peak = append(peak, float64(s.PeakMillicores))
	}
	if len(mem) < MinSamples {
		return Size{}, false
	}
	memory := max(roundUp(int64(math.Ceil(percentile(mem, 0.95)*MemoryHeadroom)), memoryStep), memoryMin)
	request := max(roundUp(int64(math.Ceil(percentile(avg, 0.5))), cpuRequestStp), cpuRequestMin)
	limit := max(roundUp(int64(math.Ceil(percentile(peak, 0.95))), cpuLimitStep), cpuLimitStep)
	if !c.Memory.IsZero() {
		memory = min(memory, c.Memory.Value())
	}
	if !c.CPU.IsZero() {
		limit = min(limit, c.CPU.MilliValue())
	}
	request = min(request, limit)
	return Size{
		CPURequest: resource.NewMilliQuantity(request, resource.DecimalSI).String(),
		CPULimit:   resource.NewMilliQuantity(limit, resource.DecimalSI).String(),
		Memory:     resource.NewQuantity(memory, resource.BinarySI).String(),
	}, true
}

// Count is how many of the samples Suggest would use.
func Count(samples []Sample) int {
	n := 0
	for _, s := range samples {
		if s.PeakMemoryBytes > 0 && s.Duration > 0 && s.CPUSeconds >= 0 && s.PeakMillicores >= 0 {
			n++
		}
	}
	return n
}

// percentile is the nearest-rank percentile p (0..1) of v.
func percentile(v []float64, p float64) float64 {
	s := slices.Sorted(slices.Values(v))
	rank := max(int(math.Ceil(p*float64(len(s)))), 1)
	return s[rank-1]
}

func roundUp(v, step int64) int64 { return (v + step - 1) / step * step }
