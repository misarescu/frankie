package spec

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// frk-32: the decision log numbers each entry once, and AGENTS.md names a
// next number that is still free.
func TestDecisionLogNumbersAreUniqueAndNextIsFree(t *testing.T) {
	log, err := os.ReadFile("../../docs/spec/00-vision-and-decisions.md")
	if err != nil {
		t.Fatal(err)
	}
	rowRe := regexp.MustCompile(`(?m)^\| D(\d+) \|`)
	seen := map[int]int{}
	highest := 0
	for _, m := range rowRe.FindAllSubmatch(log, -1) {
		n, _ := strconv.Atoi(string(m[1]))
		seen[n]++
		highest = max(highest, n)
	}
	for n, c := range seen {
		if c > 1 {
			t.Errorf("decision D%d appears %d times in the decision log", n, c)
		}
	}

	agents, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`The next decision is D(\d+)`).FindSubmatch(agents)
	if m == nil {
		t.Fatal("AGENTS.md does not say which decision is next")
	}
	next, _ := strconv.Atoi(string(m[1]))
	if next <= highest {
		t.Errorf("AGENTS.md says the next decision is D%d, but the log already reaches D%d", next, highest)
	}
}
