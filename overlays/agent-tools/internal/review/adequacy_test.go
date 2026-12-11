package review

import (
	"testing"

	"github.com/wesnel/agent-tools/internal/redcheck"
)

// adequacySuites is one red-check suite, of *_test.txt files.
var adequacySuites = []redcheck.Suite{{Name: "txt", Test: "true", TestFiles: []string{"*_test.txt"}}}

// A commit of red-check's JSON is refused where red-check would not have
// written it: a verdict its suites do not give would raise no finding, or
// one with no test files to place it at.
func TestBadCommit(t *testing.T) {
	bySuite := map[string]redcheck.Suite{"txt": adequacySuites[0], "sh": {Name: "sh", Test: "true", TestFiles: []string{"*.sh"}}}
	suite := func(name, verdict string) *redcheck.SuiteCheck {
		return &redcheck.SuiteCheck{Suite: name, Verdict: verdict}
	}
	for _, c := range []struct {
		name    string
		check   redcheck.Check
		refused bool
	}{
		{"no suites, no test files", redcheck.Check{Verdict: redcheck.NoTestFiles, Suites: []*redcheck.SuiteCheck{}}, false},
		{"the worst of its suites", redcheck.Check{Verdict: redcheck.PassesWithoutChange, Suites: []*redcheck.SuiteCheck{
			suite("txt", redcheck.FailsWithoutChange), suite("sh", redcheck.PassesWithoutChange)}}, false},
		{"passes-without-change with no suites", redcheck.Check{Verdict: redcheck.PassesWithoutChange,
			Suites: []*redcheck.SuiteCheck{}}, true},
		{"no-test-files with a suite", redcheck.Check{Verdict: redcheck.NoTestFiles, Suites: []*redcheck.SuiteCheck{
			suite("txt", redcheck.PassesWithoutChange)}}, true},
		{"better than its worst suite", redcheck.Check{Verdict: redcheck.FailsAsAsserted, Suites: []*redcheck.SuiteCheck{
			suite("txt", redcheck.FailsAsAsserted), suite("sh", redcheck.PassesWithoutChange)}}, true},
		{"an unknown verdict", redcheck.Check{Verdict: "passes", Suites: []*redcheck.SuiteCheck{}}, true},
		{"a suite it was not given", redcheck.Check{Verdict: redcheck.PassesWithoutChange,
			Suites: []*redcheck.SuiteCheck{suite("go", redcheck.PassesWithoutChange)}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if why := badCommit(&c.check, bySuite); (why != "") != c.refused {
				t.Errorf("refused %v (%q), want %v", why != "", why, c.refused)
			}
		})
	}
}
