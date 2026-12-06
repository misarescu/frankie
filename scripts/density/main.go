package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "density:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: density measure|compare ... (see scripts/density/density.go)")
	}
	switch args[0] {
	case "measure":
		return measure(ctx, args[1:], out)
	case "compare":
		return compare(args[1:], out)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// Measurement is what measure writes and compare reads.
type Measurement struct {
	Project string `json:"project"`
	Since   string `json:"since"`
	Until   string `json:"until"`
	Steps   []Step `json:"steps"`
}

func measure(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("measure", flag.ContinueOnError)
	base := fs.String("url", os.Getenv("FRANKIE_URL"), "control plane or web URL (default $FRANKIE_URL)")
	tokenFile := fs.String("token-file", "", "file holding a personal API token (frk_...)")
	project := fs.String("project", "", "project name")
	since := fs.String("since", "", "window start, RFC3339")
	until := fs.String("until", "", "window end, RFC3339 (default now)")
	outFile := fs.String("out", "", "write the samples as JSON to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *base == "" || *tokenFile == "" || *project == "" || *since == "" {
		return errors.New("--url, --token-file, --project and --since are required")
	}
	raw, err := os.ReadFile(*tokenFile)
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	m, err := fetch(ctx, *base, strings.TrimSpace(string(raw)), *project, *since, *until)
	if err != nil {
		return err
	}
	if *outFile != "" {
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return fmt.Errorf("encode samples: %w", err)
		}
		if err := os.WriteFile(*outFile, append(b, '\n'), 0o600); err != nil {
			return fmt.Errorf("write samples: %w", err)
		}
	}
	report(out, m)
	return nil
}

func fetch(ctx context.Context, base, token, project, since, until string) (Measurement, error) {
	q := url.Values{"project": {project}, "since": {since}}
	if until != "" {
		q.Set("until", until)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/metrics/steps?"+q.Encode(), nil)
	if err != nil {
		return Measurement{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return Measurement{}, fmt.Errorf("fetch steps: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return Measurement{}, fmt.Errorf("fetch steps: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var steps []Step
	if err := json.NewDecoder(resp.Body).Decode(&steps); err != nil {
		return Measurement{}, fmt.Errorf("decode steps: %w", err)
	}
	return Measurement{Project: project, Since: since, Until: until, Steps: steps}, nil
}

func report(out io.Writer, m Measurement) {
	say(out, "project %s, %d agent steps, %s to %s\n\n", m.Project, len(m.Steps), m.Since, orNow(m.Until))
	say(out, "%-13s %5s %10s %10s\n", "phase", "n", "median s", "p90 s")
	for _, r := range Summary(m.Steps) {
		say(out, "%-13s %5d %10.1f %10.1f\n", r.Phase, r.N, r.Median, r.P90)
	}
	peaks := PeakPerNode(m.Steps)
	say(out, "\npeak concurrent agent steps per node\n")
	nodes := make([]string, 0, len(peaks))
	for n := range peaks {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)
	for _, n := range nodes {
		say(out, "%-40s %3d\n", n, peaks[n])
	}
	if len(nodes) == 0 {
		say(out, "(no step with a node, a ready time and an end)\n")
	}
}

func orNow(s string) string {
	if s == "" {
		return "now"
	}
	return s
}

func load(path string) (Measurement, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Measurement{}, fmt.Errorf("read %s: %w", path, err)
	}
	var m Measurement
	if err := json.Unmarshal(b, &m); err != nil {
		return Measurement{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return m, nil
}

func compare(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	beforeFile := fs.String("before", "", "measurement before the change (measure --out)")
	afterFile := fs.String("after", "", "measurement after the change")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *beforeFile == "" || *afterFile == "" {
		return errors.New("--before and --after are required")
	}
	before, err := load(*beforeFile)
	if err != nil {
		return err
	}
	after, err := load(*afterFile)
	if err != nil {
		return err
	}
	say(out, "%-13s %9s %9s %8s %8s  %s\n", "phase", "before s", "after s", "gain %", "p", "verdict")
	for _, v := range ComparePhases(before.Steps, after.Steps) {
		verdict := "not kept"
		if v.Keep {
			verdict = "keep"
		}
		say(out, "%-13s %9.1f %9.1f %8.1f %8.4f  %s (n %d vs %d): %s\n", v.Phase, v.BaseMedian, v.HeadMedian, v.Gain, v.P, verdict, v.Base, v.Head, v.Reason)
	}
	bp, ap := PeakPerNode(before.Steps), PeakPerNode(after.Steps)
	bn, bv := MaxPeak(bp)
	an, av := MaxPeak(ap)
	say(out, "\npeak concurrent agent steps on one node: before %d (%s), after %d (%s)\n", bv, bn, av, an)
	return nil
}

// say writes a report line; a failed write to the terminal is not worth a failure.
func say(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format, args...)
}
