package github

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const coverageThresholdsPath = "../../../.coverage-thresholds.json"

// TestCoverageThresholdsFileMatchesWorkflowGate pins .coverage-thresholds.json
// (the file ACMM's "Coverage gate" criterion looks for) to the floors the
// v2-tests.yml gate really enforces, so the file cannot become a stale copy.
func TestCoverageThresholdsFileMatchesWorkflowGate(t *testing.T) {
	wf, err := os.ReadFile(v2TestsWorkflowPath)
	if err != nil {
		t.Fatalf("read workflow: %v", err)
	}
	text := string(wf)

	start := strings.Index(text, "declare -A PKG_THRESHOLD=(")
	if start < 0 {
		t.Fatal("PKG_THRESHOLD block not found in v2-tests.yml")
	}
	block := text[start:]
	end := strings.Index(block, "\n          )\n")
	if end < 0 {
		t.Fatal("end of PKG_THRESHOLD block not found in v2-tests.yml")
	}
	block = block[:end]

	want := map[string]int{}
	entry := regexp.MustCompile(`(?m)^\s+\[([\w/-]+)\]=(\d+)`)
	for _, m := range entry.FindAllStringSubmatch(block, -1) {
		n, _ := strconv.Atoi(m[2])
		want[m[1]] = n
	}
	if len(want) == 0 {
		t.Fatal("parsed no floors from v2-tests.yml")
	}

	def := regexp.MustCompile(`(?m)^\s+THRESHOLD=(\d+)\s*$`).FindStringSubmatch(text)
	if def == nil {
		t.Fatal("default THRESHOLD not found in v2-tests.yml")
	}
	wantDefault, _ := strconv.Atoi(def[1])

	raw, err := os.ReadFile(coverageThresholdsPath)
	if err != nil {
		t.Fatalf("read thresholds file: %v", err)
	}
	var got struct {
		DefaultFloor int            `json:"default_floor"`
		Floors       map[string]int `json:"floors"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("parse thresholds file: %v", err)
	}

	if got.DefaultFloor != wantDefault {
		t.Errorf("default_floor = %d, workflow THRESHOLD = %d", got.DefaultFloor, wantDefault)
	}
	for pkg, w := range want {
		if g, ok := got.Floors[pkg]; !ok {
			t.Errorf("floor for %q missing from .coverage-thresholds.json (workflow: %d)", pkg, w)
		} else if g != w {
			t.Errorf("floor for %q = %d, workflow = %d", pkg, g, w)
		}
	}
	for pkg := range got.Floors {
		if _, ok := want[pkg]; !ok {
			t.Errorf("floor for %q in .coverage-thresholds.json is not in the workflow", pkg)
		}
	}
}
