package runner

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What the runner measures of its own pod (M21, D275).
//
// The runner is the main process of the agent container, so its cgroup (v2) is
// the container's: the harness, the agent's commands and the workspace clone
// all run in it, and the service sidecars of a pod (each its own container) do
// not. Memory is what the kernel charges the cgroup, page cache included, so
// it is what the container's limit counts and not the working set. Under Kata
// the cgroup is the guest kernel's view of the container: it leaves out the
// guest kernel's own memory and what the host charges for the VM (D103, D106),
// so it is a lower bound of the pod's footprint on the node and is compared
// with the container's limit, not with the pod's guest memory.

const (
	cgroupRoot         = "/sys/fs/cgroup"
	defaultSampleEvery = 5 * time.Second
	// minCPUWindow is the shortest window a CPU rate is taken over: a rate over
	// a shorter one is noise, not a peak.
	minCPUWindow = time.Second
)

// Usage is what a session's pod used between the runner's Start call and the
// session's end. A zero field is one the runner could not read.
type Usage struct {
	// PeakMemoryBytes is memory.peak of the container's cgroup when the kernel
	// has it (Linux 5.19), or the highest memory.current of the samples, or the
	// higher of both. memory.peak counts from the cgroup's creation, so it
	// includes the runner's own start.
	PeakMemoryBytes int64 `json:"peakMemoryBytes"`
	// CPUSeconds is the CPU time (user and system) the cgroup used from the
	// first sample to the last.
	CPUSeconds float64 `json:"cpuSeconds"`
	// PeakCPUMillicores is the highest CPU rate over a window between two
	// samples (about 5 s), in thousandths of a core.
	PeakCPUMillicores int `json:"peakCPUMillicores"`
}

// CgroupDir is the directory of the cgroup v2 this process runs in, or "" when
// there is none (cgroup v1, or not Linux). It is the path in /proc/self/cgroup
// under the mount; a container with its own cgroup namespace sees itself as
// the root, so that is where the path leads then.
func CgroupDir() string { return cgroupDirOf("/proc/self/cgroup", cgroupRoot) }

func cgroupDirOf(procCgroup, root string) string {
	f, err := os.Open(procCgroup)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// v2 is the single line "0::<path>"; v1 lines name controllers.
		rest, ok := strings.CutPrefix(sc.Text(), "0::")
		if !ok {
			continue
		}
		for _, dir := range []string{filepath.Join(root, rest), root} {
			if _, err := os.Stat(filepath.Join(dir, "memory.current")); err == nil {
				return dir
			}
			if _, err := os.Stat(filepath.Join(dir, "cpu.stat")); err == nil {
				return dir
			}
		}
	}
	return ""
}

// Sampler reads a cgroup's memory and CPU every interval until Stop.
type Sampler struct {
	dir  string
	now  func() time.Time
	stop chan struct{}
	done chan struct{}

	mu             sync.Mutex
	hasMem, hasCPU bool
	peakMem        int64
	cpuFirst       int64 // usage_usec at the first sample
	cpuLast        int64 // and at the latest
	winCPU         int64 // usage_usec where the open window began
	winAt          time.Time
	peakMilli      int
	result         *Usage
	stopped        bool
}

// StartSampler samples the cgroup in dir at once and then every interval
// (defaultSampleEvery when zero). A dir of "" or one with nothing readable
// samples nothing, and Stop returns nil: a missing measurement never fails a
// session.
func StartSampler(dir string, every time.Duration) *Sampler {
	s := &Sampler{dir: dir, now: time.Now, stop: make(chan struct{}), done: make(chan struct{})}
	if every <= 0 {
		every = defaultSampleEvery
	}
	if dir == "" {
		close(s.done)
		return s
	}
	s.sample(s.now())
	go func() {
		defer close(s.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case now := <-t.C:
				s.sample(now)
			}
		}
	}()
	return s
}

// Stop takes a last sample and returns the usage, or nil when nothing could be
// read. It can be called again and returns the same value.
func (s *Sampler) Stop() *Usage {
	s.mu.Lock()
	if s.stopped {
		defer s.mu.Unlock()
		return s.result
	}
	s.stopped = true
	s.mu.Unlock()
	close(s.stop)
	<-s.done
	if s.dir != "" {
		s.sample(s.now())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasMem && !s.hasCPU {
		return nil
	}
	u := &Usage{PeakMemoryBytes: s.peakMem, PeakCPUMillicores: s.peakMilli}
	if s.hasCPU {
		u.CPUSeconds = float64(s.cpuLast-s.cpuFirst) / 1e6
	}
	s.result = u
	return u
}

// sample reads the cgroup's files at time at. A file that is missing or does
// not parse leaves its measure as it was.
func (s *Sampler) sample(at time.Time) {
	mem, hasCur := readInt(filepath.Join(s.dir, "memory.current"))
	peak, hasPeak := readInt(filepath.Join(s.dir, "memory.peak"))
	cpu, hasCPU := readCPUUsec(filepath.Join(s.dir, "cpu.stat"))

	s.mu.Lock()
	defer s.mu.Unlock()
	if hasCur || hasPeak {
		s.hasMem = true
		s.peakMem = max(s.peakMem, mem, peak)
	}
	if !hasCPU {
		return
	}
	if !s.hasCPU {
		s.hasCPU, s.cpuFirst, s.cpuLast, s.winCPU, s.winAt = true, cpu, cpu, cpu, at
		return
	}
	if cpu < s.cpuLast { // a counter never goes back; ignore a read that says so
		return
	}
	s.cpuLast = cpu
	// A window shorter than minCPUWindow stays open until a sample ends a
	// longer one; its CPU time is counted in the total either way.
	if window := at.Sub(s.winAt); window >= minCPUWindow {
		milli := int(float64(cpu-s.winCPU) / float64(window.Microseconds()) * 1000)
		s.peakMilli = max(s.peakMilli, milli)
		s.winCPU, s.winAt = cpu, at
	}
}

// readInt reads a file holding one integer. memory.peak and memory.max can
// hold "max", which is no measurement.
func readInt(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// readCPUUsec reads usage_usec from a cpu.stat file.
func readCPUUsec(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n, err == nil && n >= 0
		}
	}
	return 0, false
}
