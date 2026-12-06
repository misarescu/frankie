package runner

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// cgroupFiles writes the files of a fake cgroup v2 directory; an empty value
// leaves the file out.
func cgroupFiles(t *testing.T, dir, current, peak string, usageUsec int64) {
	t.Helper()
	write := func(name, content string) {
		path := filepath.Join(dir, name)
		if content == "" {
			_ = os.Remove(path)
			return
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("memory.current", current)
	write("memory.peak", peak)
	cpu := ""
	if usageUsec >= 0 {
		cpu = fmt.Sprintf("usage_usec %d\nuser_usec %d\nsystem_usec 0\nnr_periods 0\n", usageUsec, usageUsec)
	}
	write("cpu.stat", cpu)
}

// newFakeSampler is a sampler on dir that the test drives by hand.
func newFakeSampler(dir string, now time.Time) *Sampler {
	return &Sampler{dir: dir, now: func() time.Time { return now }, stop: make(chan struct{}), done: make(chan struct{})}
}

func TestSamplerReadsPeakMemoryAndCPU_M21(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		// each sample: memory.current, memory.peak ("" = no file), usage_usec at t0+5s*i
		samples []struct {
			current, peak string
			usec          int64
		}
		want *Usage
	}{
		{
			name: "memory.peak wins over the samples",
			samples: []struct {
				current, peak string
				usec          int64
			}{{"100", "500", 0}, {"900", "2000", 5_000_000}, {"300", "2000", 6_000_000}},
			want: &Usage{PeakMemoryBytes: 2000, CPUSeconds: 6, PeakCPUMillicores: 1000},
		},
		{
			name: "without memory.peak the highest sample is the peak",
			samples: []struct {
				current, peak string
				usec          int64
			}{{"100", "", 0}, {"900", "", 2_500_000}, {"300", "", 2_500_000}},
			want: &Usage{PeakMemoryBytes: 900, CPUSeconds: 2.5, PeakCPUMillicores: 500},
		},
		{
			name: "the peak CPU window is the busiest, not the average",
			samples: []struct {
				current, peak string
				usec          int64
			}{{"1", "", 0}, {"1", "", 500_000}, {"1", "", 10_500_000}, {"1", "", 11_000_000}},
			want: &Usage{PeakMemoryBytes: 1, CPUSeconds: 11, PeakCPUMillicores: 2000},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s := newFakeSampler(dir, t0.Add(time.Duration(len(tt.samples)-1)*5*time.Second))
			for i, smp := range tt.samples {
				cgroupFiles(t, dir, smp.current, smp.peak, smp.usec)
				s.sample(t0.Add(time.Duration(i) * 5 * time.Second))
			}
			close(s.done)
			// Stop's own last sample reads the files as they are now: the last ones.
			got := s.Stop()
			if got == nil || got.PeakMemoryBytes != tt.want.PeakMemoryBytes || math.Abs(got.CPUSeconds-tt.want.CPUSeconds) > 1e-9 || got.PeakCPUMillicores != tt.want.PeakCPUMillicores {
				t.Errorf("usage = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSamplerMissingFilesMeanNoUsage_M21(t *testing.T) {
	t.Run("no files", func(t *testing.T) {
		s := StartSampler(t.TempDir(), time.Millisecond)
		if got := s.Stop(); got != nil {
			t.Errorf("usage = %+v, want nil", got)
		}
	})
	t.Run("no cgroup", func(t *testing.T) {
		if got := StartSampler("", time.Millisecond).Stop(); got != nil {
			t.Errorf("usage = %+v, want nil", got)
		}
	})
	t.Run("a directory that does not exist", func(t *testing.T) {
		if got := StartSampler(filepath.Join(t.TempDir(), "gone"), time.Millisecond).Stop(); got != nil {
			t.Errorf("usage = %+v, want nil", got)
		}
	})
	t.Run("memory only", func(t *testing.T) {
		dir := t.TempDir()
		cgroupFiles(t, dir, "4096", "", -1)
		got := StartSampler(dir, time.Millisecond).Stop()
		if got == nil || got.PeakMemoryBytes != 4096 || got.CPUSeconds != 0 || got.PeakCPUMillicores != 0 {
			t.Errorf("usage = %+v, want only memory", got)
		}
	})
	t.Run("cpu only", func(t *testing.T) {
		dir := t.TempDir()
		cgroupFiles(t, dir, "", "", 1_000_000)
		got := StartSampler(dir, time.Millisecond).Stop()
		if got == nil || got.PeakMemoryBytes != 0 {
			t.Errorf("usage = %+v, want no memory", got)
		}
	})
	t.Run("files that do not parse", func(t *testing.T) {
		dir := t.TempDir()
		cgroupFiles(t, dir, "max", "max", -1)
		if got := StartSampler(dir, time.Millisecond).Stop(); got != nil {
			t.Errorf("usage = %+v, want nil", got)
		}
	})
}

// A sampler that runs on its own sees what a session did between its start and
// its stop, and Stop is safe to call again.
func TestSamplerRunsUntilStopped_M21(t *testing.T) {
	dir := t.TempDir()
	cgroupFiles(t, dir, "1000", "", 0)
	s := StartSampler(dir, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	cgroupFiles(t, dir, "7000", "", 3_000_000)
	first := s.Stop()
	if first == nil || first.PeakMemoryBytes != 7000 || first.CPUSeconds != 3 {
		t.Fatalf("usage = %+v", first)
	}
	cgroupFiles(t, dir, "9000", "", 9_000_000)
	if again := s.Stop(); again != first {
		t.Errorf("second Stop = %+v, want the first %+v", again, first)
	}
}

func TestCgroupDirOf_M21(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "kubepods", "pod1")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	proc := func(content string) string {
		path := filepath.Join(t.TempDir(), "cgroup")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	cgroupFiles(t, root, "1", "", 0)
	if got := cgroupDirOf(proc("0::/\n"), root); got != root {
		t.Errorf("own cgroup namespace: %q, want %q", got, root)
	}
	// The path is not visible (a namespace was set up differently): the mount is.
	if got := cgroupDirOf(proc("0::/kubepods/pod1\n"), root); got != root {
		t.Errorf("path without files: %q, want the root %q", got, root)
	}
	cgroupFiles(t, nested, "1", "", 0)
	if got := cgroupDirOf(proc("0::/kubepods/pod1\n"), root); got != nested {
		t.Errorf("nested: %q, want %q", got, nested)
	}
	// cgroup v1 has no unified line, and a missing file no cgroup.
	if got := cgroupDirOf(proc("12:memory:/kubepods\n1:name=systemd:/\n"), root); got != "" {
		t.Errorf("cgroup v1: %q, want none", got)
	}
	if got := cgroupDirOf(filepath.Join(t.TempDir(), "none"), root); got != "" {
		t.Errorf("no /proc file: %q, want none", got)
	}
}
