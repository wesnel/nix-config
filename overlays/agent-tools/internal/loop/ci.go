package loop

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/plans"
)

// Check is one CI check on a commit.
type Check struct {
	Name     string `json:"name"`
	State    string `json:"state"` // pending, passed or failed
	Required bool   `json:"required"`
	URL      string `json:"url"`
	Job      int64  `json:"job,omitempty"`
	// Logs is the command that prints a failed or cancelled GitHub Actions
	// job's log.
	Logs string `json:"logs,omitempty"`
	// OnBase is the same check's state on the base branch, or "absent" when
	// the base never ran it, which proves nothing either way.
	OnBase string `json:"onBase,omitempty"`
}

// CI summarises the checks on a PR's head.
type CI struct {
	PR      int    `json:"pr"`
	Branch  string `json:"branch"`
	HeadOid string `json:"headOid"`
	// ExpectedOid is the commit the PR's head should be: the one asked for,
	// or the head branch's tip on GitHub when the PR has not caught up with
	// a push. Until headOid matches it, State is awaitingHead and no checks
	// are reported, so a previous head's checks are never taken for its own.
	ExpectedOid string   `json:"expectedOid,omitempty"`
	State       string   `json:"state"` // awaitingHead, none, pending, failed, cancelled or passed
	Pending     []string `json:"pending"`
	Failed      []Check  `json:"failed"`
	Cancelled   []Check  `json:"cancelled"`
}

// finished reports whether CI has reached a result on the expected head.
func (c *CI) finished() bool {
	return c.State == "passed" || c.State == "failed" || c.State == "cancelled"
}

const contextFields = `__typename
	... on CheckRun { name status conclusion detailsUrl databaseId isRequired(pullRequestNumber: $number)
		checkSuite { workflowRun { event file { path } workflow { name } } } }
	... on StatusContext { context state targetUrl isRequired(pullRequestNumber: $number) }`

type checkContext struct {
	Typename   string `json:"__typename"`
	Name       string
	Status     string
	Conclusion string
	DetailsURL string
	DatabaseID int64
	CheckSuite struct {
		WorkflowRun *struct {
			Event    string
			File     *struct{ Path string }
			Workflow struct{ Name string }
		}
	}
	Context    string
	State      string
	TargetURL  string
	IsRequired bool
}

type rollup struct {
	Contexts struct {
		Nodes []checkContext
	}
}

var failedConclusions = map[string]bool{"FAILURE": true, "TIMED_OUT": true, "ACTION_REQUIRED": true, "STARTUP_FAILURE": true}

// checks lists the commit's checks. Of the check runs that share a
// workflow file, triggering event and job name, as a run cancelled by
// concurrency and the newer run that replaced it do, only the latest (the
// highest job ID) is kept. The workflow's name stands in for its file where
// GitHub gives none. Every check run outside GitHub Actions is kept, since
// two of one name, such as two GitHub Apps' checks, need not be reruns.
func (r *rollup) checks() []Check {
	if r == nil {
		return nil
	}
	var out []Check
	latest := map[string]int{} // a check run's key: its index in out
	for _, c := range r.Contexts.Nodes {
		if c.Typename != "CheckRun" {
			out = append(out, c.statusCheck())
			continue
		}
		check := c.runCheck()
		run := c.CheckSuite.WorkflowRun
		if run == nil {
			out = append(out, check)
			continue
		}
		workflow := "name:" + run.Workflow.Name
		if run.File != nil {
			workflow = "file:" + run.File.Path
		}
		key := strings.Join([]string{workflow, run.Event, c.Name}, "\x00")
		if i, ok := latest[key]; ok {
			if out[i].Job < check.Job {
				out[i] = check
			}
			continue
		}
		latest[key] = len(out)
		out = append(out, check)
	}
	return out
}

func (c *checkContext) runCheck() Check {
	state := "passed"
	switch {
	case c.Status != "COMPLETED":
		state = "pending"
	case c.Conclusion == "CANCELLED":
		state = "cancelled"
	case failedConclusions[c.Conclusion]:
		state = "failed"
	}
	check := Check{Name: c.Name, State: state, Required: c.IsRequired, URL: c.DetailsURL}
	// Outside a workflow run, the database ID names no GitHub Actions job
	// whose log logs could fetch.
	if c.CheckSuite.WorkflowRun != nil {
		check.Job = c.DatabaseID
	}
	return check
}

func (c *checkContext) statusCheck() Check {
	state := map[string]string{"PENDING": "pending", "EXPECTED": "pending", "SUCCESS": "passed"}[c.State]
	if state == "" {
		state = "failed"
	}
	return Check{Name: c.Context, State: state, Required: c.IsRequired, URL: c.TargetURL}
}

// baseStates gives each check name's state on the base. A name is failed
// there only when every check of that name failed: two GitHub Apps' checks
// can share a name, and either may be the one failing on the head.
func baseStates(r *rollup) map[string]string {
	states := map[string]string{}
	for _, c := range r.checks() {
		if state, ok := states[c.Name]; !ok || state == "failed" {
			states[c.Name] = c.State
		}
	}
	return states
}

// ciStatus reports the checks on a PR's head commit, compared with its base.
// The head is expected to be want, or for an open PR the head branch's tip
// on GitHub, which a push moves at once while the PR's head follows later.
// Closed and merged PRs keep their recorded head even if the branch moves.
func ciStatus(ctx context.Context, slug string, number int, want string) (*CI, error) {
	owner, name, _ := strings.Cut(slug, "/")
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	var data struct {
		Repository struct {
			PullRequest struct {
				State       string
				HeadRefName string
				HeadRefOid  string
				HeadRef     *struct {
					Target struct{ Oid string }
				}
				BaseRef *struct {
					Target struct{ StatusCheckRollup *rollup }
				}
			}
		}
	}
	err := graphQL(ctx, fmt.Sprintf(`query($owner: String!, $name: String!, $number: Int!) {
		repository(owner: $owner, name: $name) { pullRequest(number: $number) {
			state headRefName headRefOid headRef { target { oid } }
			baseRef { target { ... on Commit { statusCheckRollup { contexts(first: 100) { nodes { %s } } } } } }
		} }
	}`, contextFields), vars, &data)
	if err != nil {
		return nil, err
	}
	pr := data.Repository.PullRequest
	ci := &CI{PR: number, Branch: pr.HeadRefName, HeadOid: pr.HeadRefOid, ExpectedOid: want, Pending: []string{}, Failed: []Check{}, Cancelled: []Check{}}
	if want == "" && pr.State == "OPEN" && pr.HeadRef != nil && pr.HeadRef.Target.Oid != pr.HeadRefOid {
		ci.ExpectedOid = pr.HeadRef.Target.Oid
	}
	if ci.ExpectedOid != "" && ci.ExpectedOid != pr.HeadRefOid {
		ci.State = "awaitingHead"
		return ci, nil
	}
	var head struct {
		Repository struct {
			Object *struct{ StatusCheckRollup *rollup }
		}
	}
	vars["oid"] = pr.HeadRefOid
	err = graphQL(ctx, fmt.Sprintf(`query($owner: String!, $name: String!, $number: Int!, $oid: GitObjectID!) {
		repository(owner: $owner, name: $name) {
			object(oid: $oid) { ... on Commit { statusCheckRollup { contexts(first: 100) { nodes { %s } } } } }
		}
	}`, contextFields), vars, &head)
	if err != nil {
		return nil, err
	}
	var checks []Check
	if head.Repository.Object != nil {
		checks = head.Repository.Object.StatusCheckRollup.checks()
	}
	onBase := map[string]string{}
	if pr.BaseRef != nil {
		onBase = baseStates(pr.BaseRef.Target.StatusCheckRollup)
	}
	for _, c := range checks {
		switch c.State {
		case "pending":
			ci.Pending = append(ci.Pending, c.Name)
		case "cancelled":
			c.Logs = logsCommand(number, c)
			ci.Cancelled = append(ci.Cancelled, c)
		case "failed":
			c.OnBase = onBase[c.Name]
			if c.OnBase == "" {
				c.OnBase = "absent"
			}
			c.Logs = logsCommand(number, c)
			ci.Failed = append(ci.Failed, c)
		}
	}
	switch {
	case len(checks) == 0:
		ci.State = "none"
	case len(ci.Pending) > 0:
		ci.State = "pending"
	case len(ci.Failed) > 0:
		ci.State = "failed"
	case len(ci.Cancelled) > 0:
		ci.State = "cancelled"
	default:
		ci.State = "passed"
	}
	return ci, nil
}

// logsCommand is the agent-pr logs command that prints check c's log on PR
// number, or "" for a check that is not a GitHub Actions job.
func logsCommand(number int, c Check) string {
	if c.Job == 0 {
		return ""
	}
	return fmt.Sprintf("agent-pr logs --job %d %d %s", c.Job, number, shellQuote(c.Name))
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9._/:=+-]+$`)

// shellQuote quotes s for bash and fish alike.
func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// CIStatuses reports CI on the heads of the PRs ciReadTargets resolves.
func CIStatuses(ctx context.Context, args []string) (any, error) {
	slug, numbers, err := ciReadTargets(ctx, args)
	if err != nil {
		return nil, err
	}
	out := []*CI{}
	for _, n := range numbers {
		ci, err := ciStatus(ctx, slug, n, "")
		if err != nil {
			return nil, err
		}
		out = append(out, ci)
	}
	return out, nil
}

// CIWait is what WaitCI found.
type CIWait struct {
	// Result is passed; failed, when a check fails that does not fail on the
	// base; failedOnBase, when every failing check fails on the base too;
	// cancelled, when nothing failed but a check's latest run was cancelled;
	// noChecks, when nothing failed or was cancelled but some PR's head still
	// had no checks a grace period after it became the expected head; or
	// timedOut, when some PR's state is still awaitingHead, pending, or none
	// within its grace.
	Result string `json:"result"`
	PRs    []*CI  `json:"prs"`
}

// WaitCI polls until CI has finished on every PR's expected head, or the
// timeout passes. sha names the commit a single PR's head is expected to be.
// A head that has no checks grace after WaitCI first sees it as the PR's
// expected head counts as finished, with no checks; the grace restarts when
// the head moves, since a new head's checks take time to register.
func WaitCI(ctx context.Context, args []string, sha string, timeout, interval, grace time.Duration) (*CIWait, bool, error) {
	slug, numbers, err := ciTargets(ctx, args)
	if err != nil {
		return nil, false, err
	}
	want := ""
	if sha != "" {
		if len(numbers) != 1 {
			return nil, false, refuse("--sha names one head, so it takes exactly one PR; run `agent-pr wait ci --sha REV PR` for each")
		}
		if want, err = fullOid(ctx, sha); err != nil {
			return nil, false, err
		}
	}
	seen := map[int]ciSighting{}
	deadline := now(ctx).Add(timeout)
	for {
		out, settled, err := pollCI(ctx, slug, numbers, want, seen, grace)
		if err != nil {
			return nil, false, err
		}
		left := deadline.Sub(now(ctx))
		if settled || left <= 0 {
			if !settled {
				out.Result = "timedOut"
			}
			logEvent(ctx, plans.Event{Kind: "ci-waited", Summary: out.Result + ": " + prList(numbers)})
			return out, settled, nil
		}
		sleep(ctx, min(interval, left))
	}
}

type ciSighting struct {
	oid string
	at  time.Time
}

func pollCI(ctx context.Context, slug string, numbers []int, want string, seen map[int]ciSighting, grace time.Duration) (*CIWait, bool, error) {
	out := &CIWait{Result: "passed", PRs: []*CI{}}
	settled := true
	for _, n := range numbers {
		ci, err := ciStatus(ctx, slug, n, want)
		if err != nil {
			return nil, false, err
		}
		out.PRs = append(out.PRs, ci)
		finished, noCheck := ciSettled(ctx, n, ci, seen, grace)
		settled = settled && finished
		if noCheck {
			out.Result = worse(out.Result, "noChecks")
		}
		if len(ci.Cancelled) > 0 {
			out.Result = worse(out.Result, "cancelled")
		}
		for _, c := range ci.Failed {
			if c.OnBase != "failed" {
				out.Result = worse(out.Result, "failed")
			} else {
				out.Result = worse(out.Result, "failedOnBase")
			}
		}
	}
	return out, settled, nil
}

// resultRank orders wait ci's results for finished CI, the worst last.
var resultRank = []string{"passed", "noChecks", "cancelled", "failedOnBase", "failed"}

func worse(a, b string) string {
	if slices.Index(resultRank, b) > slices.Index(resultRank, a) {
		return b
	}
	return a
}

func ciSettled(ctx context.Context, n int, ci *CI, seen map[int]ciSighting, grace time.Duration) (bool, bool) {
	noChecks := false
	finished := ci.finished()
	if ci.State != "awaitingHead" {
		if s, ok := seen[n]; !ok || s.oid != ci.HeadOid {
			seen[n] = ciSighting{ci.HeadOid, now(ctx)}
		}
		if ci.State == "none" && now(ctx).Sub(seen[n].at) >= grace {
			finished, noChecks = true, true
		}
	}
	return finished, noChecks
}

var hexOid = regexp.MustCompile(`^[0-9a-f]{40}$`)

// fullOid resolves a revision to a full commit ID, accepting a full ID this
// checkout lacks.
func fullOid(ctx context.Context, rev string) (string, error) {
	if hexOid.MatchString(rev) {
		return rev, nil
	}
	if oid, err := git.In(ctx).Run("rev-parse", "--verify", "-q", rev+"^{commit}"); err == nil {
		return oid, nil
	}
	return "", refuse("%s is not a commit here; pass the full 40-character commit ID as `--sha`", rev)
}

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-_]`)

// Logs returns the end of a failed or cancelled GitHub Actions job's log on
// a PR's head: the check findCheck picks.
func Logs(ctx context.Context, pr string, check string, job int64, lines int) (string, error) {
	slug, numbers, err := ciReadTargets(ctx, []string{pr})
	if err != nil {
		return "", err
	}
	number := numbers[0]
	ci, err := ciStatus(ctx, slug, number, "")
	if err != nil {
		return "", err
	}
	c, err := findCheck(ci, number, check, job)
	if err != nil {
		return "", err
	}
	if c.Job == 0 {
		return "", refuse("%s is not a GitHub Actions job, so agent-pr cannot fetch its log; name %s in the report for the operator", check, c.URL)
	}
	raw, err := gh.Raw(ctx, fmt.Sprintf("repos/%s/actions/jobs/%d/logs", slug, c.Job))
	if err != nil {
		return "", err
	}
	all := strings.Split(escapes.ReplaceAllString(string(raw), ""), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

// findCheck is the failed or cancelled check on PR number's head named
// check, with job ID job unless job is 0. Without a job ID, a name that
// several such checks share is refused, since each can be another
// workflow's job.
func findCheck(ci *CI, number int, check string, job int64) (Check, error) {
	var found []Check
	for _, c := range slices.Concat(ci.Failed, ci.Cancelled) {
		if c.Name == check && (job == 0 || c.Job == job) {
			found = append(found, c)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		var commands []string
		for _, c := range found {
			if command := logsCommand(number, c); command != "" {
				commands = append(commands, "`"+command+"`")
			}
		}
		return Check{}, refuse("%d failed or cancelled checks on #%d are named %q; run the logs command of the one you want: %s",
			len(found), number, check, strings.Join(commands, ", "))
	case ci.State == "awaitingHead":
		return Check{}, refuse("#%d's head is not yet %s on GitHub, so its checks are not in; retry `agent-pr ci %d` after the head updates",
			number, ci.ExpectedOid, number)
	}
	return Check{}, refuse("no failed or cancelled check named %q on #%d; `agent-pr ci %d` lists its checks", check, number, number)
}

// ciReadTargets accepts any explicit PR number; ciStatus checks GitHub
// access when reading it. Branch and default selection retain targetsIn's
// viewer-scoped convenience behavior.
func ciReadTargets(ctx context.Context, args []string) (string, []int, error) {
	repo, err := repository(ctx)
	if err != nil {
		return "", nil, err
	}
	if len(args) == 0 {
		numbers, err := targetsIn(ctx, repo, nil)
		return repo.Slug, numbers, err
	}
	var numbers []int
	for _, arg := range args {
		if number, ok := prNumber(arg); ok {
			numbers = append(numbers, number)
			continue
		}
		resolved, err := targetsIn(ctx, repo, []string{arg})
		if err != nil {
			return "", nil, err
		}
		numbers = append(numbers, resolved...)
	}
	return repo.Slug, numbers, nil
}

// ciTargets resolves wait ci's viewer-owned open PRs, by number or branch.
// targetsIn also serves status, request, wait reviews and end.
func ciTargets(ctx context.Context, args []string) (string, []int, error) {
	repo, err := repository(ctx)
	if err != nil {
		return "", nil, err
	}
	numbers, err := targetsIn(ctx, repo, args)
	return repo.Slug, numbers, err
}

// targetsIn is ciTargets in repo.
func targetsIn(ctx context.Context, repo *Repo, args []string) ([]int, error) {
	if len(args) == 0 {
		branch, err := currentBranch(ctx)
		if err != nil {
			return nil, err
		}
		n, err := branchPR(ctx, repo, branch)
		if err != nil {
			return nil, err
		}
		return []int{n}, nil
	}
	var out []int
	for _, a := range args {
		n, ok := prNumber(a)
		var err error
		if ok {
			err = checkPR(ctx, repo, n)
		} else {
			n, err = branchPR(ctx, repo, a)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func prNumber(arg string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
	return n, err == nil && n > 0
}

type prHead struct {
	Number            int
	State             string
	IsCrossRepository bool
	Author            *login
}

func (p *prHead) byViewer(repo *Repo) bool {
	return p != nil && p.State == "OPEN" && p.Author != nil && p.Author.Login == repo.Viewer
}

const prHeadFields = `number state isCrossRepository author { login }`

// checkPR refuses a number that is not an open PR by the viewer in repo.
func checkPR(ctx context.Context, repo *Repo, number int) error {
	owner, name, _ := strings.Cut(repo.Slug, "/")
	var data struct {
		Repository struct{ PullRequest *prHead }
	}
	err := graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!) {
		repository(owner: $owner, name: $name) { pullRequest(number: $number) { `+prHeadFields+` } }
	}`, map[string]any{"owner": owner, "name": name, "number": number}, &data)
	if err == nil && !data.Repository.PullRequest.byViewer(repo) {
		err = refuse("#%d is not an open pull request by %s in %s, which this operation requires; "+
			"name one that is, or leave this one to the operator", number, repo.Viewer, repo.Slug)
	}
	return err
}

// branchPR finds the open PR by the viewer whose head is local's upstream
// branch, when that is on repo, or else the branch named local on GitHub.
func branchPR(ctx context.Context, repo *Repo, local string) (int, error) {
	remotes, err := githubRemotes(ctx)
	if err != nil {
		return 0, err
	}
	head := local
	remote, _ := git.In(ctx).Run("config", "--get", "branch."+local+".remote")
	merge, _ := git.In(ctx).Run("config", "--get", "branch."+local+".merge")
	if remotes[remote] == repo.Slug && strings.HasPrefix(merge, "refs/heads/") {
		head = strings.TrimPrefix(merge, "refs/heads/")
	}
	owner, name, _ := strings.Cut(repo.Slug, "/")
	var data struct {
		Repository struct {
			PullRequests struct{ Nodes []*prHead }
		}
	}
	err = graphQL(ctx, `query($owner: String!, $name: String!, $head: String!) {
		repository(owner: $owner, name: $name) {
			pullRequests(headRefName: $head, states: [OPEN], first: 20) { nodes { `+prHeadFields+` } }
		}
	}`, map[string]any{"owner": owner, "name": name, "head": head}, &data)
	if err != nil {
		return 0, err
	}
	for _, pr := range data.Repository.PullRequests.Nodes {
		if pr.byViewer(repo) && !pr.IsCrossRepository {
			return pr.Number, nil
		}
	}
	return 0, refuse("%s is not the head of an open pull request by %s in %s; name the pull request by number, "+
		"or open one with `agent-pr open`", head, repo.Viewer, repo.Slug)
}
