package activities

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/sandbox"
)

// runScript runs benchmarkScript in a shell, with base and head directories that
// hold a file `value`, and returns what it printed.
func runScript(t *testing.T, commands []string, runs int, metric string) (string, error) {
	t.Helper()
	root := t.TempDir()
	for _, side := range []string{"base", "head"} {
		if err := os.MkdirAll(filepath.Join(root, side), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The suite reads its measurement from the checkout it runs in.
	if err := os.WriteFile(filepath.Join(root, "base", "value"), []byte("100"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "head", "value"), []byte("80"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := benchmarkScript(filepath.Join(root, "base"), filepath.Join(root, "head"), filepath.Join(root, "out"), commands, runs, metric)
	out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput()
	return string(out), err
}

// M21 (D272): the script takes each side's measurement from its own checkout,
// alternating which side goes first, and prints only the samples.
func TestBenchmarkScriptM21(t *testing.T) {
	out, err := runScript(t, []string{`echo noise; echo "METRIC latency $(cat value) ms"; echo "METRIC other 1"`}, 4, "")
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{
		"SAMPLE base 1 METRIC latency 100 ms", "SAMPLE head 1 METRIC latency 80 ms",
		"SAMPLE head 2 METRIC latency 80 ms", "SAMPLE base 2 METRIC latency 100 ms",
		"SAMPLE base 3 METRIC latency 100 ms", "SAMPLE head 3 METRIC latency 80 ms",
		"SAMPLE head 4 METRIC latency 80 ms", "SAMPLE base 4 METRIC latency 100 ms",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	log := parseBenchmarkLog(out)
	if len(log.base) != 4 || len(log.head) != 4 || log.metric != "latency" || log.unit != "ms" || log.failure != nil {
		t.Errorf("parsed = %+v", log)
	}
	if log.base[0] != 100 || log.head[0] != 80 {
		t.Errorf("samples = %v / %v", log.base, log.head)
	}
}

func TestBenchmarkScriptNamedMetricM21(t *testing.T) {
	out, err := runScript(t, []string{`echo "METRIC first 5"; echo "METRIC second $(cat value)"`}, 4, "second")
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	log := parseBenchmarkLog(out)
	if log.metric != "second" || len(log.base) != 4 || log.base[0] != 100 {
		t.Errorf("parsed = %+v", log)
	}
}

// Several commands run in order, each as its own shell command, even with quotes in them.
func TestBenchmarkScriptCommandsM21(t *testing.T) {
	out, err := runScript(t, []string{`X='it'"'"'s'; echo "$X" >/dev/null`, `echo "METRIC m $(cat value)"`}, 4, "")
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if log := parseBenchmarkLog(out); len(log.head) != 4 {
		t.Errorf("parsed = %+v\n%s", log, out)
	}
}

// A suite that fails stops the script and says on which side and in which run.
func TestBenchmarkScriptFailureM21(t *testing.T) {
	out, err := runScript(t, []string{`echo "METRIC m $(cat value)"; if [ "$(cat value)" = 80 ]; then echo broken on head >&2; exit 3; fi`}, 4, "")
	if err == nil {
		t.Fatalf("the script succeeded:\n%s", out)
	}
	log := parseBenchmarkLog(out)
	if log.failure == nil || log.failure.side != "head" || log.failure.run != 1 || log.failure.exit != 3 || !strings.Contains(log.failure.tail, "broken on head") {
		t.Errorf("failure = %+v\n%s", log.failure, out)
	}
	if len(log.base) != 1 || len(log.head) != 0 {
		t.Errorf("samples before the failure: base %v head %v", log.base, log.head)
	}
}

func TestParseBenchmarkLogIgnoresNoiseM21(t *testing.T) {
	log := parseBenchmarkLog("pod noise\nSAMPLE base 1 METRIC t 5 s\nSAMPLE base 2 METRIC t fast s\nSAMPLE mid 1 METRIC t 1\nSAMPLE head 1 METRIC t 4 s\n")
	if len(log.base) != 1 || len(log.head) != 1 || log.metric != "t" || log.unit != "s" {
		t.Errorf("parsed = %+v", log)
	}
}

const baseSHA = "0123456789abcdef0123456789abcdef01234567"

func benchGate(exit int, logTail string) domain.CommandGateDetails {
	return domain.CommandGateDetails{Image: "img", Commands: []domain.CommandResult{{Command: "script", ExitCode: &exit, LogTail: logTail}}}
}

// samples renders a script log with the given samples; head runs come after base.
func samples(metric string, base, head []string) string {
	var b strings.Builder
	for i, v := range base {
		b.WriteString("SAMPLE base " + string(rune('1'+i)) + " METRIC " + metric + " " + v + " ms\n")
	}
	for i, v := range head {
		b.WriteString("SAMPLE head " + string(rune('1'+i)) + " METRIC " + metric + " " + v + " ms\n")
	}
	return b.String()
}

// M21 (D272): the verdict comes from the samples the control plane compares.
func TestJudgeBenchmarkM21(t *testing.T) {
	base := []string{"100", "101", "99", "100", "102", "98"}
	better := []string{"80", "81", "79", "80", "82", "78"}
	tests := []struct {
		name         string
		gate         domain.CommandGateDetails
		passed       bool
		inconclusive bool
		errHas       string
	}{
		{"a clear gain is kept", benchGate(0, samples("t", base, better)), true, false, ""},
		{"no gain is not kept", benchGate(0, samples("t", base, base)), false, false, ""},
		{"a regression is not kept", benchGate(0, samples("t", better, base)), false, false, ""},
		{"the suite fails on the head", benchGate(1, "SAMPLE base 1 METRIC t 100 ms\nFAIL head 1 2\nboom\n"), false, false, "exited 2 on the head, run 1"},
		{"the suite fails on the base", benchGate(1, "FAIL base 1 2\nboom\n"), false, true, "exited 2 on the base, run 1"},
		{"the suite prints no metric", benchGate(0, ""), false, true, "0 of 6 runs on the base"},
		{"the change stops printing the metric", benchGate(0, samples("t", base, better[:3])), false, false, "3 of 6 runs on the change"},
		{"the pod could not check out the commit", domain.CommandGateDetails{Error: "checking out the commit failed: no such commit"}, false, false, "checking out"},
		{"the script never ran", domain.CommandGateDetails{Commands: []domain.CommandResult{{Command: "script", Reason: "not run"}}}, false, false, "did not run"},
		{"killed without a report", benchGate(137, samples("t", base[:1], nil)), false, false, "exited 137"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := domain.BenchmarkDetails{Suite: "bench", Better: domain.BetterLower, MinGain: 2, Runs: 6}
			judgeBenchmark(&d, tt.gate)
			if d.Passed() != tt.passed || d.Inconclusive != tt.inconclusive {
				t.Errorf("passed = %v, inconclusive = %v; details %+v", d.Passed(), d.Inconclusive, d)
			}
			if !strings.Contains(d.Error, tt.errHas) {
				t.Errorf("error = %q, want it to contain %q", d.Error, tt.errHas)
			}
			out := benchmarkOutcome("step", d)
			if out.Passed != tt.passed || out.Inconclusive != tt.inconclusive || out.Summary == "" {
				t.Errorf("outcome = %+v", out)
			}
		})
	}
}

// The coder is told the numbers: both sides' samples and medians, the gain, p.
func TestBenchmarkFeedbackM21(t *testing.T) {
	d := domain.BenchmarkDetails{Suite: "bench", Better: domain.BetterLower, MinGain: 5, Runs: 6}
	judgeBenchmark(&d, benchGate(0, samples("latency", []string{"100", "101", "99", "100", "102", "98"}, []string{"97", "98", "96", "97", "99", "95"})))
	out := benchmarkOutcome("step", d)
	if out.Passed {
		t.Fatalf("a 3%% gain passed a 5%% minimum: %+v", d)
	}
	for _, want := range []string{"`bench`", "`latency`", "lower is better", "[100, 101, 99, 100, 102, 98] ms", "[97, 98, 96, 97, 99, 95] ms",
		"median 100 ms", "median 97 ms", "Gain 3.00%", "at least 5.00%", "Mann-Whitney", "one thing at a time"} {
		if !strings.Contains(out.Feedback, want) {
			t.Errorf("feedback lacks %q:\n%s", want, out.Feedback)
		}
	}
	if !strings.Contains(out.Summary, "base median 100 ms") || !strings.Contains(out.Summary, "change median 97 ms") || !strings.Contains(out.Summary, "6 runs each") {
		t.Errorf("summary = %s", out.Summary)
	}
}

func TestBenchmarkFeedbackOnAHeadFailureM21(t *testing.T) {
	d := domain.BenchmarkDetails{Suite: "bench", Better: domain.BetterLower, Runs: 6}
	judgeBenchmark(&d, benchGate(1, "FAIL head 2 1\npanic: nil map\n"))
	out := benchmarkOutcome("step", d)
	if out.Passed || out.Inconclusive || !strings.Contains(out.Feedback, "panic: nil map") || !strings.Contains(out.Feedback, "exited 1 on the head") {
		t.Errorf("outcome = %+v", out)
	}
}

// benchFixture runs RunBenchmarkGate in the activity fixture.
func (f *gateFixture) benchmark(t *testing.T, req BenchmarkRequest) (GateOutcome, domain.BenchmarkDetails) {
	t.Helper()
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "benchmark", Kind: domain.StepGate, Attempt: 1})
	req.RunID, req.StepRunID, req.StepID, req.Branch, req.CommitSHA = f.run.RunID, stepRunID, "benchmark", f.run.Branch, pushedSHA
	v, err := activityEnv(f.a).ExecuteActivity(f.a.RunBenchmarkGate, f.in, req)
	if err != nil {
		t.Fatalf("RunBenchmarkGate: %v", err)
	}
	var out GateOutcome
	if err := v.Get(&out); err != nil {
		t.Fatal(err)
	}
	results, _ := f.a.Store.ListGateResultsForRun(t.Context(), uuid.MustParse(f.run.RunID))
	if len(results) != 1 || results[0].Type != domain.GateBenchmark {
		t.Fatalf("results = %+v", results)
	}
	var d domain.BenchmarkDetails
	if err := json.Unmarshal(results[0].Details, &d); err != nil {
		t.Fatal(err)
	}
	return out, d
}

// M21 (D272): one fresh pod at the head with the base beside it, the script as
// its one command, the suite's services; the pod is deleted and the result
// recorded as a benchmark gate result; a retry reports the same outcome.
func TestRunBenchmarkGatePodM21(t *testing.T) {
	f := newGateFixture(t, code(0), code(0))
	req := BenchmarkRequest{BaseSHA: baseSHA, Suite: "bench", Commands: []string{"mise run bench", "echo done"}, Runs: 6,
		Better: domain.BetterLower, MinGain: 2, Timeout: 90 * time.Minute}
	out, d := f.benchmark(t, req)
	if len(f.created) != 1 {
		t.Fatalf("pods = %d", len(f.created))
	}
	pod := f.created[0]
	if pod.Labels[sandbox.RoleLabel] != sandbox.RoleGate {
		t.Errorf("labels = %v", pod.Labels)
	}
	clone := pod.Spec.InitContainers[0]
	if containerEnv(clone.Env, "GATE_SHA") != pushedSHA || containerEnv(clone.Env, "GATE_BASE_SHA") != baseSHA {
		t.Errorf("clone env: sha %q, base %q", containerEnv(clone.Env, "GATE_SHA"), containerEnv(clone.Env, "GATE_BASE_SHA"))
	}
	if len(pod.Spec.InitContainers) != 2 {
		t.Fatalf("init containers = %d, want the clone and the script", len(pod.Spec.InitContainers))
	}
	script := pod.Spec.InitContainers[1].Command[2]
	for _, want := range []string{"sh -c 'mise run bench' && sh -c 'echo done'", sandbox.GateBaseDir, sandbox.GateRepoDir, "-le 6"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if got := time.Duration(*pod.Spec.ActiveDeadlineSeconds) * time.Second; got != 90*time.Minute {
		t.Errorf("deadline = %s, want the gate's 1h30m", got)
	}
	// The fake pod has no real log: no samples, which cannot be judged.
	if out.Passed || !out.Inconclusive || d.Suite != "bench" || d.BaseSHA != baseSHA || d.HeadSHA != pushedSHA || d.Runs != 6 {
		t.Errorf("outcome = %+v, details = %+v", out, d)
	}
	if pods, _ := f.kube.CoreV1().Pods("frankie-agents").List(t.Context(), metav1.ListOptions{}); len(pods.Items) != 0 {
		t.Errorf("pods left behind: %d", len(pods.Items))
	}
}

func TestRunBenchmarkGateRunsOnlyTheServicesTheSuiteNamesM21(t *testing.T) {
	cfg := "services: [postgres:17]\n"
	for _, tt := range []struct {
		name     string
		services []string
		want     string
	}{
		{"none", []string{}, "clone,check-0"},
		{"named", []string{"postgres"}, "svc-postgres,clone,check-0"},
		{"all", nil, "svc-postgres,clone,check-0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newGateFixtureWithFiles(t, map[string]string{".factory/config.yaml": cfg}, code(0), code(0), code(0))
			f.benchmark(t, BenchmarkRequest{BaseSHA: baseSHA, Suite: "bench", Commands: []string{"x"}, Services: tt.services, Runs: 4, Better: domain.BetterLower})
			var names []string
			for _, c := range f.created[0].Spec.InitContainers {
				names = append(names, c.Name)
			}
			if got := strings.Join(names, ","); got != tt.want {
				t.Errorf("init containers = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestRunBenchmarkGateRefusesAnEmptyRequestM21(t *testing.T) {
	f := newGateFixture(t, code(0))
	stepRunID := startStep(t, f.a, StepStart{RunID: f.run.RunID, StepID: "benchmark", Kind: domain.StepGate, Attempt: 1})
	_, err := activityEnv(f.a).ExecuteActivity(f.a.RunBenchmarkGate, f.in, BenchmarkRequest{RunID: f.run.RunID, StepRunID: stepRunID, StepID: "benchmark", Runs: 6})
	if err == nil || !strings.Contains(err.Error(), "needs the suite's commands") {
		t.Errorf("err = %v", err)
	}
}
