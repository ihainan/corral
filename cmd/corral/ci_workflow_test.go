package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// parseWorkflowJobs extracts top-level job blocks under "jobs:" from a GitHub
// Actions workflow YAML using indentation, without adding external YAML deps.
func parseWorkflowJobs(t *testing.T, body string) map[string]string {
	t.Helper()
	lines := strings.Split(body, "\n")
	inJobs := false
	jobHeaderRe := regexp.MustCompile(`^  ([A-Za-z0-9_-]+):\s*(?:#.*)?$`)

	jobs := make(map[string]string)
	var curName string
	var curLines []string
	flush := func() {
		if curName != "" {
			jobs[curName] = strings.Join(curLines, "\n")
		}
	}

	for _, line := range lines {
		if !inJobs {
			if strings.TrimSpace(line) == "jobs:" && !strings.HasPrefix(line, " ") {
				inJobs = true
			}
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#") {
			break
		}
		if m := jobHeaderRe.FindStringSubmatch(line); m != nil {
			flush()
			curName = m[1]
			if _, dup := jobs[curName]; dup {
				t.Fatalf("duplicate job %q in ci.yml", curName)
			}
			curLines = []string{line}
			continue
		}
		if curName != "" {
			curLines = append(curLines, line)
		}
	}
	flush()
	return jobs
}

func parseJobNeeds(t *testing.T, jobName, jobBody string) []string {
	t.Helper()
	lines := strings.Split(jobBody, "\n")
	inlineRe := regexp.MustCompile(`^    needs:\s*\[([^\]]*)\]\s*(?:#.*)?$`)
	scalarRe := regexp.MustCompile(`^    needs:\s*([A-Za-z0-9_-]+)\s*(?:#.*)?$`)
	blockRe := regexp.MustCompile(`^    needs:\s*(?:#.*)?$`)
	itemRe := regexp.MustCompile(`^      -\s*([A-Za-z0-9_-]+)\s*(?:#.*)?$`)

	for i, line := range lines {
		if m := inlineRe.FindStringSubmatch(line); m != nil {
			var out []string
			for _, part := range strings.Split(m[1], ",") {
				item := strings.TrimSpace(part)
				if item != "" {
					out = append(out, item)
				}
			}
			return out
		}
		if m := scalarRe.FindStringSubmatch(line); m != nil {
			return []string{m[1]}
		}
		if blockRe.MatchString(line) {
			var out []string
			for j := i + 1; j < len(lines); j++ {
				trimmed := strings.TrimSpace(lines[j])
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if m := itemRe.FindStringSubmatch(lines[j]); m != nil {
					out = append(out, m[1])
					continue
				}
				break
			}
			return out
		}
	}
	t.Errorf("job %q missing needs declaration", jobName)
	return nil
}

func assertNeedsExact(t *testing.T, jobName string, got, want []string) {
	t.Helper()
	seen := make(map[string]bool, len(got))
	for _, n := range got {
		if seen[n] {
			t.Errorf("job %q has duplicate needs entry %q", jobName, n)
		}
		seen[n] = true
	}
	gotSorted := slices.Clone(got)
	wantSorted := slices.Clone(want)
	slices.Sort(gotSorted)
	slices.Sort(wantSorted)
	if !slices.Equal(gotSorted, wantSorted) {
		t.Errorf("job %q needs = %v, want exact set %v", jobName, got, want)
	}
}

func TestCIWorkflowShardingAndRequiredChecks(t *testing.T) {
	body := repoRootFile(t, ".github/workflows/ci.yml")

	// Disallow matrix strategies and continue-on-error in CI workflow.
	for _, forbidden := range []string{"continue-on-error", "strategy:", "matrix:"} {
		if strings.Contains(body, forbidden) {
			t.Errorf(".github/workflows/ci.yml must not contain %q", forbidden)
		}
	}

	jobs := parseWorkflowJobs(t, body)

	// Required branch-protection status check job names must stay intact.
	for _, req := range []string{"test", "race", "vulncheck"} {
		if _, ok := jobs[req]; !ok {
			t.Fatalf(".github/workflows/ci.yml missing required job %q", req)
		}
	}

	jobIfAlwaysRe := regexp.MustCompile(`(?m)^    if:\s*always\(\)\s*(?:#.*)?$`)

	// Verify aggregator job "test".
	testJob := jobs["test"]
	assertNeedsExact(t, "test", parseJobNeeds(t, "test", testJob), []string{
		"lint",
		"test-web-0",
		"test-web-1",
		"test-web-2",
		"test-web-3",
		"test-rest",
	})
	if !jobIfAlwaysRe.MatchString(testJob) {
		t.Errorf("job %q must set job-level if: always()", "test")
	}

	// Verify aggregator job "race".
	raceJob := jobs["race"]
	assertNeedsExact(t, "race", parseJobNeeds(t, "race", raceJob), []string{
		"race-web-0",
		"race-web-1",
		"race-web-2",
		"race-web-3",
		"race-rest",
	})
	if !jobIfAlwaysRe.MatchString(raceJob) {
		t.Errorf("job %q must set job-level if: always()", "race")
	}

	// Verify each web shard job calls scripts/ci-web-shard.sh N 4 with matching index and total.
	const shardTotal = 4
	shardCallRe := regexp.MustCompile(`scripts/ci-web-shard\.sh\s+(\d+)\s+(\d+)\b`)
	for i := range shardTotal {
		wantShard := fmt.Sprintf("%d", i)
		wantTotal := fmt.Sprintf("%d", shardTotal)

		testName := fmt.Sprintf("test-web-%d", i)
		testBody, ok := jobs[testName]
		if !ok {
			t.Errorf("missing job %q", testName)
		} else {
			matches := shardCallRe.FindAllStringSubmatch(testBody, -1)
			if len(matches) != 1 || matches[0][1] != wantShard || matches[0][2] != wantTotal {
				t.Errorf("job %q must invoke scripts/ci-web-shard.sh %s %s once, got matches %v", testName, wantShard, wantTotal, matches)
			}
			if strings.Contains(testBody, " -race") {
				t.Errorf("job %q must not pass -race", testName)
			}
		}

		raceName := fmt.Sprintf("race-web-%d", i)
		raceBody, ok := jobs[raceName]
		if !ok {
			t.Errorf("missing job %q", raceName)
		} else {
			matches := shardCallRe.FindAllStringSubmatch(raceBody, -1)
			if len(matches) != 1 || matches[0][1] != wantShard || matches[0][2] != wantTotal {
				t.Errorf("job %q must invoke scripts/ci-web-shard.sh %s %s once, got matches %v", raceName, wantShard, wantTotal, matches)
			}
			if !strings.Contains(raceBody, " -race") {
				t.Errorf("job %q must pass -race", raceName)
			}
		}
	}
}
