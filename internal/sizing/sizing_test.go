package sizing

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
)

func quantityCap(cpu, mem string) Cap {
	return Cap{CPU: resource.MustParse(cpu), Memory: resource.MustParse(mem)}
}

// samples builds n identical one-minute steps.
func samples(n int, memGi float64, avgMilli, peakMilli int) []Sample {
	out := make([]Sample, n)
	for i := range out {
		out[i] = Sample{PeakMemoryBytes: int64(memGi * (1 << 30)), CPUSeconds: float64(avgMilli) / 1000 * 60, PeakMillicores: peakMilli, Duration: time.Minute}
	}
	return out
}

func TestSuggest(t *testing.T) { // M21 D276
	c := quantityCap("2", "3Gi")
	tests := []struct {
		name    string
		samples []Sample
		cap     Cap
		want    Size
		ok      bool
	}{
		{"memory is p95 times 1.25 up to 256Mi", samples(5, 1, 250, 900), c, Size{"300m", "1", "1280Mi"}, true},
		{"memory at least 512Mi", samples(5, 0.1, 10, 50), c, Size{"100m", "500m", "512Mi"}, true},
		{"held to the cap", samples(5, 2.9, 1900, 4000), c, Size{"1900m", "2", "3Gi"}, true},
		{"request never above limit", samples(5, 1, 800, 400), c, Size{"500m", "500m", "1280Mi"}, true},
		{"no cap leaves it", samples(5, 4, 100, 4100), Cap{}, Size{"100m", "4500m", "5Gi"}, true},
		{"too few samples", samples(4, 1, 250, 900), c, Size{}, false},
		{"steps without readings are skipped", append(samples(4, 1, 250, 900), Sample{}), c, Size{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Suggest(tt.samples, tt.cap)
			if ok != tt.ok || got != tt.want {
				t.Errorf("Suggest = %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestSuggestPercentiles(t *testing.T) { // M21 D276
	// 20 steps with memory 100..2000 MiB: the nearest-rank p95 is the 19th.
	var ss []Sample
	for i := 1; i <= 20; i++ {
		ss = append(ss, Sample{PeakMemoryBytes: int64(i) * 100 << 20, CPUSeconds: 30, PeakMillicores: 100 * i, Duration: time.Minute})
	}
	got, ok := Suggest(ss, Cap{})
	// memory 1900Mi*1.25 = 2375Mi -> 2560Mi; average 500m; peak p95 1900m -> 2
	want := Size{"500m", "2", "2560Mi"}
	if !ok || got != want {
		t.Errorf("Suggest = %+v, %v; want %+v", got, ok, want)
	}
	if n := Count(ss); n != 20 {
		t.Errorf("Count = %d, want 20", n)
	}
}

func TestSizeParse(t *testing.T) { // M21 D276
	c := quantityCap("2", "3Gi")
	tests := []struct {
		name string
		size Size
		want string // substring of the error, empty for none
	}{
		{"fits", Size{"500m", "2", "3Gi"}, ""},
		{"request above limit", Size{"2", "1", "1Gi"}, "above cpuLimit"},
		{"limit above cap", Size{"500m", "3", "1Gi"}, "cpuLimit 3 is above the platform's cap 2"},
		{"memory above cap", Size{"500m", "1", "4Gi"}, "memory 4Gi is above the platform's cap 3Gi"},
		{"not a quantity", Size{"fast", "1", "1Gi"}, "not a quantity"},
		{"zero", Size{"0", "1", "1Gi"}, "must be positive"},
		{"empty", Size{}, "not a quantity"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.size.Parse(c)
			if (err == nil) != (tt.want == "") || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Parse = %v; want %q", err, tt.want)
			}
		})
	}
}

func TestClamp(t *testing.T) { // M21 D276
	got, ok := Size{"2", "3", "6Gi"}.Clamp(quantityCap("1", "4Gi"))
	if !ok || got != (Size{"1", "1", "4Gi"}) {
		t.Errorf("Clamp = %+v, %v", got, ok)
	}
	if got, ok := (Size{"500m", "1", "1Gi"}).Clamp(quantityCap("2", "3Gi")); !ok || got != (Size{"500m", "1", "1Gi"}) {
		t.Errorf("Clamp within the cap = %+v, %v", got, ok)
	}
	if _, ok := (Size{"x", "1", "1Gi"}).Clamp(Cap{}); ok {
		t.Error("Clamp of a size that does not parse reported ok")
	}
}
