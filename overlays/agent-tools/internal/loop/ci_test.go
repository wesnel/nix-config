package loop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
)

type fakeCheck struct {
	name, status, conclusion string
	job                      int64
	workflow                 string // the GitHub Actions workflow it ran in, if any
	path                     string // the workflow's file, if GitHub gives it
	event                    string // what started the workflow run, by default pull_request
}

type fakeCIPR struct {
	author, state, head string
	cross               bool
	headOid             string // the PR's head
	branchOid           string // the head branch's tip on GitHub
}

// fakeCI answers the GraphQL that ci, wait ci and logs make, for the viewer
// "me" in o/r. tick, when set, runs on every sleep of a wait.
type fakeCI struct {
	prs    map[int]*fakeCIPR
	checks map[string][]fakeCheck // by commit
	base   []fakeCheck
	tick   func()
	// repo is the checkout, and ctx aims the package's git at it, with f
	// for GitHub and clock for the time.
	repo  *checkout
	ctx   context.Context
	clock time.Time
}

// contexts is the statusCheckRollup of checks.
func contexts(checks []fakeCheck) any {
	nodes := []any{}
	for _, c := range checks {
		node := map[string]any{"__typename": "CheckRun", "name": c.name, "status": c.status,
			"conclusion": c.conclusion, "detailsUrl": "https://ci/" + c.name, "databaseId": c.job, "isRequired": false,
			"checkSuite": map[string]any{"workflowRun": nil}}
		if c.workflow != "" {
			var file any
			if c.path != "" {
				file = map[string]any{"path": c.path}
			}
			node["checkSuite"] = map[string]any{"workflowRun": map[string]any{"workflow": map[string]any{"name": c.workflow},
				"event": cmp.Or(c.event, "pull_request"), "file": file}}
		}
		nodes = append(nodes, node)
	}
	return map[string]any{"statusCheckRollup": map[string]any{"contexts": map[string]any{"nodes": nodes}}}
}

func (f *fakeCI) graphQL(_ context.Context, query string, vars map[string]any, out any) error {
	head := func(n int, pr *fakeCIPR) map[string]any {
		return map[string]any{"number": n, "state": pr.state, "isCrossRepository": pr.cross, "author": map[string]any{"login": pr.author}}
	}
	var data any
	switch {
	case strings.Contains(query, "viewer { login }"):
		data = map[string]any{"viewer": map[string]any{"login": "me"},
			"repository": map[string]any{"id": "R", "nameWithOwner": "o/r", "defaultBranchRef": map[string]any{"name": "main"}}}
	case strings.Contains(query, "object(oid: $oid)"):
		data = map[string]any{"repository": map[string]any{"object": contexts(f.checks[vars["oid"].(string)])}}
	case strings.Contains(query, "headRefOid headRef"):
		pr := f.prs[vars["number"].(int)]
		if pr == nil {
			return errors.New("GraphQL: Could not resolve to a PullRequest")
		}
		var headRef any
		if pr.branchOid != "" {
			headRef = map[string]any{"target": map[string]any{"oid": pr.branchOid}}
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"state":       pr.state,
			"headRefName": pr.head, "headRefOid": pr.headOid, "headRef": headRef,
			"baseRef": map[string]any{"target": contexts(f.base)}}}}
	case strings.Contains(query, "pullRequests(headRefName"):
		nodes := []any{}
		for n, pr := range f.prs {
			if pr.head == vars["head"] && pr.state == "OPEN" {
				nodes = append(nodes, head(n, pr))
			}
		}
		data = map[string]any{"repository": map[string]any{"pullRequests": map[string]any{"nodes": nodes}}}
	case strings.Contains(query, "pullRequest(number: $number)"):
		pr := f.prs[vars["number"].(int)]
		if pr == nil {
			return errors.New("GraphQL: Could not resolve to a PullRequest")
		}
		data = map[string]any{"repository": map[string]any{"pullRequest": head(vars["number"].(int), pr)}}
	default:
		return errors.New("unexpected query: " + query)
	}
	encoded, _ := json.Marshal(data)
	return json.Unmarshal(encoded, out)
}

// ciRepo makes a checkout of o/r on branch feat, whose PR is 1, with a clock
// that sleeps without waiting, since a wait is minutes long.
func ciRepo(t *testing.T) *fakeCI {
	t.Helper()
	repo := newCheckout(t, "main")
	repo.remote("origin", "https://github.com/o/r.git")
	repo.switchTo("feat", baseID)

	f := &fakeCI{repo: repo, clock: time.Unix(0, 0), checks: map[string][]fakeCheck{}, prs: map[int]*fakeCIPR{
		1: {author: "me", state: "OPEN", head: "feat", headOid: "a1", branchOid: "a1"},
		2: {author: "josh", state: "OPEN", head: "theirs", headOid: "b1", branchOid: "b1"},
		3: {author: "me", state: "MERGED", head: "done", headOid: "c1", branchOid: "c1"},
		4: {author: "me", state: "OPEN", head: "forked", cross: true, headOid: "d1", branchOid: "d1"},
	}}
	f.ctx = withOutside(inRepo(t, repo), outside{graphQL: f.graphQL, now: func() time.Time { return f.clock },
		sleep: func(d time.Duration) {
			f.clock = f.clock.Add(d)
			if f.tick != nil {
				f.tick()
			}
		}})
	return f
}

// serveLogs answers GitHub's job log endpoint in o/r with logs, by job ID,
// and aims f's calls to GitHub's REST API at it.
func serveLogs(t *testing.T, f *fakeCI, logs map[int64]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job int64
		_, err := fmt.Sscanf(r.URL.Path, "/repos/o/r/actions/jobs/%d/logs", &job)
		log, ok := logs[job]
		if err != nil || !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, log)
	}))
	t.Cleanup(srv.Close)
	f.ctx = gh.WithAPI(env.With(f.ctx, env.From(f.ctx).Set("GH_TOKEN=test-token")), srv.URL)
}

// runLogs runs command, an agent-pr logs command a check gives, through Logs.
func runLogs(ctx context.Context, command string) (string, error) {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	job := flags.Int64("job", 0, "")
	if err := flags.Parse(strings.Fields(strings.TrimPrefix(command, "agent-pr logs "))); err != nil {
		return "", err
	}
	return Logs(ctx, flags.Arg(0), flags.Arg(1), *job, 10)
}

func targets(f *fakeCI, args ...string) ([]int, error) {
	_, numbers, err := ciTargets(f.ctx, args)
	return numbers, err
}

// argsName names a subtest after the arguments it passes.
func argsName(args []string) string {
	if len(args) == 0 {
		return "no arguments"
	}
	return strings.Join(args, " ")
}

func TestCITargets(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"1"}, {"#1"}, {"feat"}} {
		t.Run(argsName(args), func(t *testing.T) {
			t.Parallel()
			f := ciRepo(t)
			if got, err := targets(f, args...); err != nil || !reflect.DeepEqual(got, []int{1}) {
				t.Errorf("%v: %v, %v", args, got, err)
			}
		})
	}

	// A local branch is found through its upstream on GitHub.
	t.Run("branch with an upstream", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.repo.ref("refs/heads/mine", baseID)
		f.repo.set("branch.mine.remote", "origin")
		f.repo.set("branch.mine.merge", "refs/heads/feat")
		if got, err := targets(f, "mine"); err != nil || !reflect.DeepEqual(got, []int{1}) {
			t.Errorf("branch with an upstream: %v, %v", got, err)
		}
	})

	for _, args := range [][]string{{"2"}, {"3"}, {"theirs"}, {"forked"}, {"done"}, {"1", "2"}} {
		t.Run("refused/"+argsName(args), func(t *testing.T) {
			t.Parallel()
			f := ciRepo(t)
			if got, err := targets(f, args...); !refused(err) {
				t.Errorf("%v was accepted: %v, %v", args, got, err)
			}
		})
	}

	t.Run("PR that does not exist", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		if _, err := targets(f, "9"); err == nil {
			t.Error("a PR that does not exist was accepted")
		}
	})

	t.Run("branch without a PR", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.repo.switchTo("unpublished", baseID)
		if _, err := targets(f); !refused(err) {
			t.Errorf("a branch without a PR: %v", err)
		}
	})

	t.Run("detached HEAD", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.repo.switchTo("", "")
		if _, err := targets(f); !refused(err) {
			t.Errorf("a detached HEAD: %v", err)
		}
	})
}

var passing = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "SUCCESS", job: 1}}

func TestCIReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, author, state string
		fork                bool
	}{
		{"other author", "other", "OPEN", false},
		{"fork", "other", "OPEN", true},
		{"closed", "other", "CLOSED", false},
		{"merged", "other", "MERGED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := ciRepo(t)
			f.prs[2] = &fakeCIPR{author: tc.author, state: tc.state, cross: tc.fork, head: "theirs", headOid: "b1", branchOid: "b1"}
			f.checks["b1"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "FAILURE", job: 23, workflow: "tests"}}
			got, err := CIStatuses(f.ctx, []string{"#2"})
			if err != nil {
				t.Fatalf("read CI: %v", err)
			}
			ci := got.([]*CI)
			if len(ci) != 1 || ci[0].PR != 2 || ci[0].HeadOid != "b1" || ci[0].State != "failed" || len(ci[0].Failed) != 1 || ci[0].Failed[0].Job != 23 {
				t.Fatalf("CI did not report the requested PR's failed job: %+v", ci)
			}
			serveLogs(t, f, map[int64]string{23: "setup\nfailed assertion"})
			if got, err := Logs(f.ctx, "2", "build", 23, 1); err != nil || got != "failed assertion" {
				t.Fatalf("read logs = %q, %v", got, err)
			}
		})
	}
	t.Run("inaccessible PR fails", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		if got, err := CIStatuses(f.ctx, []string{"9"}); err == nil || got != nil {
			t.Fatalf("inaccessible PR returned %v, %v", got, err)
		}
	})
}

func TestCIRecordedHead(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"OPEN", "CLOSED", "MERGED"} {
		for _, branch := range []string{"newer", ""} {
			t.Run(state+"/branch="+branch, func(t *testing.T) {
				t.Parallel()
				f := ciRepo(t)
				f.prs[1].state = state
				f.prs[1].branchOid = branch
				f.checks["a1"] = passing
				ci, err := ciStatus(f.ctx, "o/r", 1, "")
				if err != nil {
					t.Fatal(err)
				}
				wantState, wantExpected := "passed", ""
				if state == "OPEN" && branch != "" {
					wantState, wantExpected = "awaitingHead", "newer"
				}
				if ci.HeadOid != "a1" || ci.State != wantState || ci.ExpectedOid != wantExpected {
					t.Fatalf("CI = %+v; want head a1, state %s, expected %q", ci, wantState, wantExpected)
				}
			})
		}
	}
}

func TestWaitCI(t *testing.T) {
	t.Parallel()
	t.Run("keys on the new head", testWaitCIKeysOnTheNewHead)
	t.Run("times out", testWaitCITimesOut)
	t.Run("no checks", testWaitCINoChecks)
	t.Run("compares with the base", testWaitCIComparesWithTheBase)
	t.Run("judges the latest run of each job", testWaitCIJudgesTheLatestRun)
}

// A workflow run cancelled by concurrency in favour of a newer run on the
// same head leaves its jobs on the commit; only each workflow and job name's
// latest run counts, and a cancelled one with no newer run is cancelled, not
// failed.
func testWaitCIJudgesTheLatestRun(t *testing.T) {
	t.Parallel()
	labeler := func(conclusion string, jobs ...int64) []fakeCheck {
		return []fakeCheck{
			{name: "Size", status: "COMPLETED", conclusion: conclusion, job: jobs[0], workflow: "Pull Request Labeler",
				path: ".github/workflows/labeler.yml"},
			{name: "Paths", status: "COMPLETED", conclusion: conclusion, job: jobs[1], workflow: "Pull Request Labeler",
				path: ".github/workflows/labeler.yml"},
		}
	}
	// failsUnlessKept is a failing Size job beside a newer passing one, each
	// changed as other says: a run that is not the failing one's replacement,
	// so the failure still counts.
	failsUnlessKept := func(t *testing.T, other func(failing, newer *fakeCheck)) {
		t.Helper()
		f := ciRepo(t)
		failing := labeler("FAILURE", 5, 6)[0]
		newer := labeler("SUCCESS", 21, 22)[0]
		other(&failing, &newer)
		f.checks["a1"] = []fakeCheck{newer, failing}
		result, _, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || result.Result != "failed" || len(result.PRs[0].Failed) != 1 {
			t.Fatalf("a failure beside another run's passing job: %+v, %v", result, err)
		}
		// Only a GitHub Actions job has a job ID, whose log logs fetches.
		want := Check{Job: failing.job, Logs: "agent-pr logs --job 5 1 Size"}
		if failing.workflow == "" {
			want = Check{}
		}
		if got := result.PRs[0].Failed[0]; got.Job != want.Job || got.Logs != want.Logs {
			t.Errorf("the failing check's job %d and logs %q; want %d and %q", got.Job, got.Logs, want.Job, want.Logs)
		}
	}

	t.Run("cancelled run superseded by a passing one", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		// The newer run is listed first, so neither order decides.
		f.checks["a1"] = append(append(labeler("SUCCESS", 21, 22), labeler("CANCELLED", 11, 12)...), passing...)
		result, settled, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || !settled || result.Result != "passed" {
			t.Fatalf("superseded cancelled run: %+v, settled %v, %v", result, settled, err)
		}
		if c := result.PRs[0]; c.State != "passed" || len(c.Failed) != 0 || len(c.Cancelled) != 0 {
			t.Errorf("superseded cancelled run: %+v", c)
		}
	})

	t.Run("same job name in another workflow", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = append(labeler("SUCCESS", 21, 22),
			fakeCheck{name: "Size", status: "COMPLETED", conclusion: "FAILURE", job: 5, workflow: "Bundle"})
		result, _, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || result.Result != "failed" || len(result.PRs[0].Failed) != 1 || result.PRs[0].Failed[0].Job != 5 {
			t.Errorf("another workflow's job of the same name: %+v, %v", result, err)
		}
	})

	// A workflow on both push and pull_request runs twice on one head.
	t.Run("same workflow started by another event", func(t *testing.T) {
		t.Parallel()
		failsUnlessKept(t, func(_, c *fakeCheck) { c.event = "push" })
	})

	// Two workflow files can share a name.
	t.Run("another workflow file of the same name", func(t *testing.T) {
		t.Parallel()
		failsUnlessKept(t, func(_, c *fakeCheck) { c.path = ".github/workflows/labeler-v2.yml" })
	})

	// Where GitHub gives no workflow file, the workflow's name tells runs
	// apart.
	t.Run("another workflow name with no file", func(t *testing.T) {
		t.Parallel()
		failsUnlessKept(t, func(failing, newer *fakeCheck) {
			failing.path, newer.path, newer.workflow = "", "", "Pull Request Sizer"
		})
	})

	// Check runs outside GitHub Actions, such as two GitHub Apps' checks of
	// one name, carry nothing that says one replaces the other.
	t.Run("same name outside GitHub Actions", func(t *testing.T) {
		t.Parallel()
		failsUnlessKept(t, func(failing, newer *fakeCheck) {
			failing.workflow, failing.path, newer.workflow, newer.path = "", "", "", ""
		})
	})

	t.Run("cancelled with no newer run", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = append(labeler("CANCELLED", 11, 12), passing...)
		result, settled, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || !settled || result.Result != "cancelled" {
			t.Fatalf("cancelled run: %+v, settled %v, %v", result, settled, err)
		}
		c := result.PRs[0]
		var names, logs []string
		for _, k := range c.Cancelled {
			names = append(names, k.Name)
			logs = append(logs, k.Logs)
		}
		if c.State != "cancelled" || len(c.Failed) != 0 || !reflect.DeepEqual(names, []string{"Size", "Paths"}) {
			t.Errorf("cancelled run: %+v", c)
		}
		// A cancelled job's log shows how far it got.
		if !reflect.DeepEqual(logs, []string{"agent-pr logs --job 11 1 Size", "agent-pr logs --job 12 1 Paths"}) {
			t.Errorf("cancelled jobs' logs commands: %q", logs)
		}
	})

	// logs takes a cancelled check as it takes a failed one: here it finds
	// the check, and refuses only because no job ID names its log.
	t.Run("logs of a cancelled check", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = []fakeCheck{{name: "deploy", status: "COMPLETED", conclusion: "CANCELLED"}}
		_, err := Logs(f.ctx, "1", "deploy", 0, 10)
		if !refused(err) || !strings.Contains(err.Error(), "not a GitHub Actions job") {
			t.Errorf("logs of a cancelled check: %v", err)
		}
		if _, err := Logs(f.ctx, "1", "other", 0, 10); !refused(err) || !strings.Contains(err.Error(), "no failed or cancelled check") {
			t.Errorf("logs of a check that is not there: %v", err)
		}
	})

	t.Run("logs of a cancelled job", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = append(labeler("CANCELLED", 11, 12), passing...)
		serveLogs(t, f, map[int64]string{11: "setup\nsizing\n\x1b[31mThe operation was canceled.\x1b[0m"})
		got, err := Logs(f.ctx, "1", "Size", 0, 2)
		if want := "sizing\nThe operation was canceled."; err != nil || got != want {
			t.Errorf("logs of a cancelled job: %q, %v; want %q", got, err, want)
		}
	})

	// Another workflow's failed job of the same name is not the cancelled
	// one, so the cancelled job's logs command fetches its own log.
	t.Run("logs command names its own job", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = append(labeler("CANCELLED", 11, 12),
			fakeCheck{name: "Size", status: "COMPLETED", conclusion: "FAILURE", job: 21, workflow: "Bundle"})
		serveLogs(t, f, map[int64]string{11: "labeler size", 21: "bundle size"})
		result, _, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || len(result.PRs[0].Cancelled) != 2 {
			t.Fatalf("a cancelled job beside a failed one of its name: %+v, %v", result, err)
		}
		command := result.PRs[0].Cancelled[0].Logs
		if got, err := runLogs(f.ctx, command); err != nil || got != "labeler size" {
			t.Errorf("%s: %q, %v", command, got, err)
		}
		// By name alone, either job could be meant.
		if _, err := Logs(f.ctx, "1", "Size", 0, 10); !refused(err) ||
			!strings.Contains(err.Error(), "agent-pr logs --job 11 1 Size") || !strings.Contains(err.Error(), "agent-pr logs --job 21 1 Size") {
			t.Errorf("logs of a name two jobs share: %v", err)
		}
	})

	t.Run("failure outranks a cancelled job", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = append(labeler("CANCELLED", 11, 12),
			fakeCheck{name: "build", status: "COMPLETED", conclusion: "FAILURE", job: 1})
		if result, _, err := WaitCI(f.ctx, nil, "", 0, 0, 0); err != nil || result.Result != "failed" {
			t.Errorf("a failure beside a cancelled job: %+v, %v", result, err)
		}
	})

	// A head that never got checks says only that CI did not run; a
	// cancelled job on another PR's head names a check that did not finish.
	t.Run("cancelled outranks no checks", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.prs[5] = &fakeCIPR{author: "me", state: "OPEN", head: "other", headOid: "e1", branchOid: "e1"}
		f.checks["e1"] = labeler("CANCELLED", 11, 12)
		result, settled, err := WaitCI(f.ctx, []string{"1", "5"}, "", 0, 0, 0)
		if err != nil || !settled || result.Result != "cancelled" || result.PRs[0].State != "none" {
			t.Errorf("cancelled beside no checks: %+v, settled %v, %v", result, settled, err)
		}
	})
}

// Right after a push the PR can still show the previous head, whose checks
// have finished; they are not the new head's result.
func testWaitCIKeysOnTheNewHead(t *testing.T) {
	t.Parallel()
	f := ciRepo(t)
	f.checks["a1"] = passing
	f.prs[1].branchOid = "a2"
	ci, err := ciStatus(f.ctx, "o/r", 1, "")
	if err != nil || ci.State != "awaitingHead" || ci.ExpectedOid != "a2" || len(ci.Failed)+len(ci.Pending) != 0 {
		t.Errorf("a lagging head: %+v, %v", ci, err)
	}

	polls := 0
	f.tick = func() {
		polls++
		switch polls {
		case 2:
			f.prs[1].headOid = "a2"
		case 3:
			f.checks["a2"] = []fakeCheck{{name: "build", status: "IN_PROGRESS"}}
		case 4:
			f.checks["a2"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "FAILURE", job: 7, workflow: "CI"}}
		}
	}
	result, settled, err := WaitCI(f.ctx, nil, "", time.Hour, time.Minute, 3*time.Minute)
	if err != nil || !settled || result.Result != "failed" || polls != 4 {
		t.Fatalf("wait: %+v, settled %v, %v after %d polls", result, settled, err, polls)
	}
	if c := result.PRs[0]; c.HeadOid != "a2" || c.Failed[0].Logs != "agent-pr logs --job 7 1 build" {
		t.Errorf("the new head's result: %+v", c)
	}
}

// --sha waits for a commit GitHub does not show yet, and gives up at the
// timeout without reporting the old head's checks.
func testWaitCITimesOut(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("f", 40)

	t.Run("waiting for a commit", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		start := f.clock
		result, settled, err := WaitCI(f.ctx, []string{"feat"}, sha, 5*time.Minute, 2*time.Minute, 0)
		if err != nil || settled || result.Result != "timedOut" {
			t.Fatalf("wait: %+v, settled %v, %v", result, settled, err)
		}
		if c := result.PRs[0]; c.State != "awaitingHead" || c.ExpectedOid != sha || c.HeadOid != "a1" {
			t.Errorf("timed out on %+v", c)
		}
		if waited := f.clock.Sub(start); waited != 5*time.Minute {
			t.Errorf("waited %s", waited)
		}
	})

	t.Run("--sha with two PRs", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		if _, _, err := WaitCI(f.ctx, []string{"1", "feat"}, sha, 0, 0, 0); !refused(err) {
			t.Errorf("--sha with two PRs: %v", err)
		}
	})

	// Within its grace, a head without checks is still waiting for them.
	t.Run("no checks within the grace", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		result, settled, _ := WaitCI(f.ctx, nil, "", time.Minute, time.Minute, 3*time.Minute)
		if settled || result.Result != "timedOut" || result.PRs[0].State != "none" {
			t.Errorf("no checks within the grace: %+v %+v", result, result.PRs[0])
		}
	})
}

// A head that still has no checks a grace period after it became the
// expected head is a result of its own, counted from when it was seen.
func testWaitCINoChecks(t *testing.T) {
	t.Parallel()
	t.Run("on the head", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		start := f.clock
		result, settled, err := WaitCI(f.ctx, nil, "", time.Hour, time.Minute, 3*time.Minute)
		if err != nil || !settled || result.Result != "noChecks" || result.PRs[0].State != "none" {
			t.Fatalf("no checks: %+v, settled %v, %v", result, settled, err)
		}
		if waited := f.clock.Sub(start); waited != 3*time.Minute {
			t.Errorf("waited %s", waited)
		}
	})

	// The old head's checks are not the new head's, and the grace starts only
	// once the PR shows the new head.
	t.Run("on a new head", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		f.prs[1].branchOid = "a2"
		polls := 0
		f.tick = func() {
			if polls++; polls == 2 {
				f.prs[1].headOid = "a2"
			}
		}
		start := f.clock
		result, settled, _ := WaitCI(f.ctx, nil, "", time.Hour, time.Minute, 3*time.Minute)
		if !settled || result.Result != "noChecks" || result.PRs[0].HeadOid != "a2" {
			t.Errorf("no checks on the new head: %+v", result)
		}
		if waited := f.clock.Sub(start); waited != 5*time.Minute {
			t.Errorf("waited %s for a head seen after 2m", waited)
		}
	})

	// A push during the grace restarts it for the new head.
	t.Run("push during the grace", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		f.prs[1].headOid, f.prs[1].branchOid = "a2", "a2"
		polls := 0
		f.tick = func() {
			if polls++; polls == 2 {
				f.prs[1].headOid, f.prs[1].branchOid = "a3", "a3"
			}
		}
		start := f.clock
		if result, _, _ := WaitCI(f.ctx, nil, "", time.Hour, time.Minute, 3*time.Minute); result.Result != "noChecks" {
			t.Errorf("after a second push: %+v", result)
		}
		if waited := f.clock.Sub(start); waited != 5*time.Minute {
			t.Errorf("waited %s for a head pushed after 2m", waited)
		}
	})

	// Checks that register within the grace are waited for.
	t.Run("checks within the grace", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		f.prs[1].headOid, f.prs[1].branchOid = "a3", "a3"
		polls := 0
		f.tick = func() {
			if polls++; polls == 2 {
				f.checks["a3"] = passing
			}
		}
		if result, _, _ := WaitCI(f.ctx, nil, "", time.Hour, time.Minute, 3*time.Minute); result.Result != "passed" {
			t.Errorf("checks within the grace: %+v", result)
		}
	})

	// A failure elsewhere outranks a head without checks.
	t.Run("failure elsewhere", func(t *testing.T) {
		t.Parallel()
		f := ciRepo(t)
		f.checks["a1"] = passing
		f.prs[1].headOid, f.prs[1].branchOid = "a4", "a4"
		f.prs[5] = &fakeCIPR{author: "me", state: "OPEN", head: "other", headOid: "e1", branchOid: "e1"}
		f.checks["e1"] = []fakeCheck{{name: "build", status: "COMPLETED", conclusion: "FAILURE", job: 1}}
		if result, settled, _ := WaitCI(f.ctx, []string{"1", "5"}, "", time.Hour, time.Minute, 0); !settled || result.Result != "failed" {
			t.Errorf("a failure beside no checks: %+v", result)
		}
	})
}

// A failure is the PR's own unless the same check fails on the base.
func testWaitCIComparesWithTheBase(t *testing.T) {
	t.Parallel()
	failing := func(names ...string) []fakeCheck {
		var out []fakeCheck
		for i, n := range names {
			out = append(out, fakeCheck{name: n, status: "COMPLETED", conclusion: "FAILURE", job: int64(i + 1), workflow: "CI"})
		}
		return out
	}
	// onBase makes a checkout whose base fails lint and passes the unit
	// tests.
	onBase := func(t *testing.T) *fakeCI {
		t.Helper()
		f := ciRepo(t)
		f.base = append(failing("lint"), fakeCheck{name: "test (unit)", status: "COMPLETED", conclusion: "SUCCESS"})
		return f
	}

	t.Run("failure the base shares", func(t *testing.T) {
		t.Parallel()
		f := onBase(t)
		f.checks["a1"] = append(failing("lint"), passing...)
		result, settled, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
		if err != nil || !settled || result.Result != "failedOnBase" || result.PRs[0].Failed[0].OnBase != "failed" {
			t.Errorf("a failure the base shares: %+v, %v", result, err)
		}
	})

	t.Run("failures of the PR's own", func(t *testing.T) {
		t.Parallel()
		f := onBase(t)
		f.checks["a1"] = failing("lint", "test (unit)", "new")
		result, _, _ := WaitCI(f.ctx, nil, "", 0, 0, 0)
		onBase := map[string]string{}
		for _, c := range result.PRs[0].Failed {
			onBase[c.Name] = c.OnBase
		}
		if result.Result != "failed" || !reflect.DeepEqual(onBase, map[string]string{"lint": "failed", "test (unit)": "passed", "new": "absent"}) {
			t.Errorf("failures of the PR's own: %s %v", result.Result, onBase)
		}
		if logs := result.PRs[0].Failed[1].Logs; logs != "agent-pr logs --job 2 1 'test (unit)'" {
			t.Errorf("logs command: %s", logs)
		}
	})

	// Two GitHub Apps' checks can share a name, and either may be the one
	// failing on the head, so a name fails on the base only when every check
	// of that name fails there.
	for name, order := range map[string][]int64{"passing listed first": {21, 5}, "failing listed first": {5, 21}} {
		t.Run("one name from two Apps on the base/"+name, func(t *testing.T) {
			t.Parallel()
			f := ciRepo(t)
			base := map[int64]fakeCheck{
				21: {name: "lint", status: "COMPLETED", conclusion: "SUCCESS", job: 21},
				5:  {name: "lint", status: "COMPLETED", conclusion: "FAILURE", job: 5},
			}
			for _, id := range order {
				f.base = append(f.base, base[id])
			}
			f.checks["a1"] = []fakeCheck{{name: "lint", status: "COMPLETED", conclusion: "FAILURE", job: 30}}
			result, _, err := WaitCI(f.ctx, nil, "", 0, 0, 0)
			if err != nil || result.Result != "failed" || result.PRs[0].Failed[0].OnBase != "passed" {
				t.Errorf("a failure one of the base's checks of its name passes: %+v, %v", result, err)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	t.Run("apostrophe and substitution remain literal", func(t *testing.T) {
		for _, shell := range []string{"sh", "fish"} {
			t.Run(shell, func(t *testing.T) {
				if _, err := exec.LookPath(shell); err != nil {
					t.Skip("literal-argument check needs " + shell)
				}
				word := "feat'`true`"
				args := []string{"-c", "printf '%s' " + shellQuote(word)}
				if shell == "fish" {
					args = append([]string{"--no-config"}, args...)
				}
				out, err := exec.CommandContext(t.Context(), shell, args...).CombinedOutput()
				if err != nil || string(out) != word {
					t.Fatalf("shell argument = %q, error %v; want %q", out, err, word)
				}
			})
		}
	})
	for in, want := range map[string]string{"build": "build", "a b": "'a b'", `it's "$x"`: `'it'\''s "$x"'`} {
		t.Run(in, func(t *testing.T) {
			if got := shellQuote(in); got != want {
				t.Errorf("%s: %s", in, got)
			}
		})
	}
}
