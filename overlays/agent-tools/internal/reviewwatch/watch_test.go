package reviewwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/availability"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/record"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

const (
	repo  = "ngrok-private/agent"
	name  = repo + "#7"
	base  = "1111111111111111111111111111111111111111"
	head  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	head2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// request is a pull request as the fake GitHub's search returns it.
type request struct {
	repo     string
	number   int
	head     string
	reviewed bool // the operator has submitted a review on it
}

// world is a watcher with everything outside it faked: GitHub, which a test
// must not reach, the clock, git, and the sessions, which cost tokens. The
// records it judges by are real files.
type world struct {
	*testing.T
	ctx context.Context
	now time.Time
	w   Watcher
	// open is what GitHub answers with; asked is each search it was sent,
	// and refuse makes it answer 401. A page holds page of them, or all.
	open   []request
	asked  []string
	refuse bool
	page   int
	// answering, where set, runs before GitHub answers.
	answering func()
	// remotes is each clone's origin, by its directory.
	remotes map[string]string
	// started is each session spawned, and dead the ones whose process
	// has ended.
	started []Job
	dead    map[string]bool
	// prepare, where set, runs in place of making a session's worktree.
	prepare  func(Job) error
	spawnErr error
}

// newWorld watches repo, and others where given, with a clone of repo alone.
func newWorld(t *testing.T, others ...string) *world {
	t.Helper()
	home := t.TempDir()
	// The seconds are ones a review record, which keeps minutes, drops.
	x := &world{T: t, now: time.Date(2026, 12, 28, 9, 0, 30, 0, time.UTC), dead: map[string]bool{}, remotes: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(x.github))
	t.Cleanup(server.Close)
	vars := append(hostpaths.TestBaked(filepath.Join(home, "config"), filepath.Join(home, "state")),
		"HOME="+home, "PATH="+os.Getenv("PATH"), "GH_TOKEN=test-token")
	x.ctx = gh.WithAPI(env.With(git.Fake(t.Context(), x.git), env.New(home, vars...)), server.URL)
	x.w = Watcher{
		Config: configured(t, append([]string{repo}, others...)...),
		Now:    func() time.Time { return x.now },
		Prepare: func(_ context.Context, j Job) (Ready, error) {
			if x.prepare == nil {
				return Ready{}, nil
			}
			return Ready{}, x.prepare(j)
		},
		Spawn: func(_ context.Context, j Job, _ Ready) (string, error) {
			x.started = append(x.started, j)
			return "*" + j.Head[:4] + "*", x.spawnErr
		},
		Alive: func(session string) (bool, error) { return !x.dead[session], nil },
	}
	x.clone(repo, "https://github.com/"+repo+".git")
	return x
}

// github answers the watcher's search with x.open, and fails the test for a
// request that could change anything.
func (x *world) github(rw http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string
		Variables map[string]any
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.Contains(body.Query, "mutation") {
		x.Errorf("the watcher sent %s %s: %q, %v", r.Method, r.URL, body.Query, err)
	}
	x.asked = append(x.asked, fmt.Sprint(body.Variables["search"]))
	if x.answering != nil {
		x.answering()
	}
	if x.refuse {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	// The cursor is how many were returned already.
	from, _ := strconv.Atoi(fmt.Sprint(body.Variables["after"]))
	to := len(x.open)
	if x.page > 0 {
		to = min(to, from+x.page)
	}
	nodes := []any{}
	for _, p := range x.open[from:to] {
		owner, repo, _ := strings.Cut(p.repo, "/")
		reviews := []any{map[string]any{"viewerDidAuthor": false}}
		if p.reviewed {
			reviews = append(reviews, map[string]any{"viewerDidAuthor": true})
		}
		nodes = append(nodes, map[string]any{"number": p.number, "headRefOid": p.head,
			"repository": map[string]any{"name": repo, "owner": map[string]any{"login": owner}},
			"reviews":    map[string]any{"nodes": reviews}})
	}
	if err := json.NewEncoder(rw).Encode(map[string]any{"data": map[string]any{"search": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": to < len(x.open), "endCursor": strconv.Itoa(to)}}}}); err != nil {
		x.Error(err)
	}
}

// clone makes the operator's clone of slug, whose origin is url.
func (x *world) clone(slug, url string) {
	x.Helper()
	dir := filepath.Join(env.From(x.ctx).Get("HOME"), "git", "github.com", filepath.FromSlash(slug))
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o700); err != nil {
		x.Fatal(err)
	}
	x.remotes[dir] = url
}

// git answers `git remote -v` in the clones, the one command a poll runs.
func (x *world) git(dir string, _ []string, _ []byte, args []string) ([]byte, string, int) {
	url, ok := x.remotes[dir]
	if !ok || !slices.Equal(args, []string{"remote", "-v"}) {
		x.Errorf("git %q in %s has no answer", args, dir)
		return nil, "fatal: unscripted\n", 128
	}
	if url == "" { // a clone git cannot read
		return nil, "fatal: not a git repository\n", 128
	}
	return []byte("origin\t" + url + " (fetch)\norigin\t" + url + " (push)\n"), "", 0
}

func (x *world) poll() *State {
	x.Helper()
	s, err := x.w.Poll(x.ctx)
	if err != nil {
		x.Fatalf("Poll: %v", err)
	}
	return s
}

// after polls once d has passed.
func (x *world) after(d time.Duration) *State {
	x.Helper()
	x.now = x.now.Add(d)
	return x.poll()
}

// run polls until the first review has started, and returns its job.
func (x *world) run() Job {
	x.Helper()
	x.poll()
	x.after(Settle)
	if len(x.started) != 1 {
		x.Fatalf("started %v, want one session", x.started)
	}
	return x.started[0]
}

// heads is the head of each session started, in order.
func (x *world) heads() []string {
	heads := []string{}
	for _, j := range x.started {
		heads = append(heads, fmt.Sprintf("%s#%d %s", j.Repo, j.Number, j.Head[:4]))
	}
	return heads
}

func (x *world) wantStarted(want ...string) {
	x.Helper()
	if got := x.heads(); !slices.Equal(got, want) {
		x.Fatalf("started %q, want %q", got, want)
	}
}

func (x *world) endTurn(j Job) {
	x.Helper()
	if err := TurnEnded(x.ctx, j.Session, x.now); err != nil {
		x.Fatal(err)
	}
}

// reviewed writes the records a complete review of j leaves, after change
// has altered them.
func (x *world) reviewed(j Job, change func(*record.Range, *record.PR)) {
	x.Helper()
	owner, repo, _ := strings.Cut(j.Repo, "/")
	r := &record.Range{Repo: j.Repo, Base: base, Head: j.Head, PR: j.Number, Title: "Review", Updated: x.now,
		Findings: []record.Finding{
			{ID: "F1", State: record.Propose, Title: "Nil map write", Reviewer: "codex", Round: 1, Kind: "bug",
				Path: "a.go", Line: 3, EndLine: 3, Side: "new", Evidence: "panics", Reason: "This panics."},
			{ID: "F2", State: record.Rebut, Title: "Slow", Reviewer: "codex", Round: 1, Kind: "perf",
				Path: "a.go", Line: 9, EndLine: 9, Side: "new", Evidence: "loops", Reason: "It runs once."}},
		Rounds: []record.Round{{ID: "R1", Reviewer: "codex", Model: "gpt-6", At: x.now, RedCheck: "session", TipChecks: "session"}}}
	p := &record.PR{Repo: j.Repo, Number: j.Number, Updated: x.now, Threads: []record.Thread{
		{ID: "T1", Finding: base + ".." + j.Head + " F1", Comment: "C1", Path: "a.go", Line: 3}}}
	if change != nil {
		change(r, p)
	}
	e := env.From(x.ctx)
	rangeFile, err := record.RangeFile(e, r.Base, r.Head)
	if err != nil {
		x.Fatal(err)
	}
	prFile, err := record.PRFile(e, owner, repo, j.Number)
	if err != nil {
		x.Fatal(err)
	}
	for path, render := range map[string]func() ([]byte, error){rangeFile: r.Render, prFile: p.Render} {
		data, err := render()
		if err == nil {
			err = os.MkdirAll(filepath.Dir(path), 0o700)
		}
		if err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
		if err != nil {
			x.Fatal(err)
		}
	}
}

func (x *world) review(s *State, key, head string) *Review {
	x.Helper()
	if p := s.PRs[key]; p != nil && p.Reviews[head] != nil {
		return p.Reviews[head]
	}
	x.Fatalf("no review of %s at %s in %v", key, head[:4], slices.Collect(maps.Keys(s.PRs)))
	return nil
}

// TestWatchIdle holds a poll with nothing new to no session and one request
// to GitHub.
func TestWatchIdle(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.poll()
	x.wantStarted()
	if len(x.asked) != 1 {
		t.Fatalf("an idle poll sent GitHub %d requests, want 1", len(x.asked))
	}
	x.open = []request{{repo: repo, number: 7, head: head}}
	j := x.run()
	x.reviewed(j, nil)
	x.endTurn(j)
	x.asked = nil
	x.after(5 * time.Minute)
	x.wantStarted(name + " aaaa")
	if len(x.asked) != 1 {
		t.Fatalf("a poll with every head reviewed sent GitHub %d requests, want 1", len(x.asked))
	}
}

func TestPoll(t *testing.T) {
	t.Parallel()
	one := []request{{repo: repo, number: 7, head: head}}
	two := append(slices.Clone(one), request{repo: repo, number: 8, head: head2})

	t.Run("asks for open requests of the operator in the repositories", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t, "ngrok-private/new")
		x.poll()
		if want := []string{"is:pr is:open archived:false review-requested:@me repo:ngrok-private/agent repo:ngrok-private/new"}; !slices.Equal(x.asked, want) {
			t.Fatalf("searched %q, want %q", x.asked, want)
		}
	})
	t.Run("reads every page", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open, x.page = two, 1
		if s := x.poll(); len(s.PRs) != 2 || len(x.asked) != 2 {
			t.Fatalf("saw %d pull requests in %d pages, want 2 in 2", len(s.PRs), len(x.asked))
		}
	})
	for _, bad := range []request{
		{repo: repo, number: 0, head: head},
		{repo: repo, number: 7, head: "--upload-pack=x"},
	} {
		t.Run(fmt.Sprintf("refuses %s#%d at %s", bad.repo, bad.number, bad.head), func(t *testing.T) {
			t.Parallel()
			x := newWorld(t)
			x.open = []request{bad}
			if s, err := x.w.Poll(x.ctx); err == nil || len(s.PRs) != 0 {
				t.Fatalf("Poll = %v, %v; want it refused", s, err)
			}
		})
	}
	t.Run("leaves a request withdrawn before its review started", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		x.poll()
		x.open = nil
		x.after(Settle)
		x.wantStarted()
	})
	t.Run("gives a session time to show as a process", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = two
		x.w.Alive = func(string) (bool, error) { return false, nil }
		x.run()
		x.after(startGrace - time.Second)
		x.wantStarted(name + " aaaa")
		x.after(time.Second)
		x.wantStarted(name+" aaaa", repo+"#8 bbbb")
	})
	t.Run("ignores another repository GitHub returns", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.clone("ngrok-private/other", "https://github.com/ngrok-private/other.git")
		x.clone("Ngrok-Private/agent", "https://github.com/ngrok-private/agent.git")
		x.open = []request{{repo: "ngrok-private/other", number: 1, head: head}, {repo: "Ngrok-Private/agent", number: 7, head: head}}
		x.poll()
		s := x.after(Settle)
		x.wantStarted("Ngrok-Private/agent#7 aaaa")
		if len(s.PRs) != 1 {
			t.Fatalf("remembered %v, want the allowed repository's alone", slices.Collect(maps.Keys(s.PRs)))
		}
	})
	t.Run("skips a repository with no clone until it has one", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t, "ngrok-private/new")
		x.open = []request{{repo: "ngrok-private/new", number: 1, head: head}}
		x.poll()
		s := x.after(Settle)
		x.wantStarted()
		if text, reported := s.Status(); len(s.PRs) != 0 || reported || strings.Contains(text, "new") {
			t.Fatalf("a repository with no clone left %v and %q, want nothing", s.PRs, text)
		}
		x.clone("ngrok-private/new", "git@github.com:ngrok-private/new.git")
		x.poll()
		x.after(Settle)
		x.wantStarted("ngrok-private/new#1 aaaa")
	})
	t.Run("skips a directory that is another repository's clone", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t, "ngrok-private/fork")
		x.clone("ngrok-private/fork", "https://github.com/wesnel/fork.git")
		x.open = []request{{repo: "ngrok-private/fork", number: 1, head: head}}
		x.poll()
		x.after(Settle)
		x.wantStarted()
		x.clone("ngrok-private/fork", "https://github.com/Ngrok-Private/fork.git")
		x.poll()
		x.after(Settle)
		x.wantStarted("ngrok-private/fork#1 aaaa")
	})
	t.Run("starts nothing where it is turned off while GitHub answers", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		x.poll()
		x.answering = func() {
			if _, err := Switch(x.ctx, true); err != nil {
				t.Error(err)
			}
		}
		x.after(Settle)
		x.wantStarted()
	})
	t.Run("skips a head the operator had already reviewed", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head, reviewed: true}}
		x.poll()
		s := x.after(Settle)
		x.wantStarted()
		if got := x.review(s, name, head).Outcome; got != Skipped {
			t.Fatalf("outcome %q, want %q", got, Skipped)
		}
		x.open[0].head = head2
		x.poll()
		x.after(Settle)
		x.wantStarted(name + " bbbb")
	})
	t.Run("waits until a head has stood", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = slices.Clone(one)
		x.poll()
		x.after(Settle - time.Second)
		x.wantStarted()
		x.open[0].head = head2
		x.after(time.Second)
		x.after(Settle - time.Second)
		x.wantStarted()
		x.after(time.Second)
		x.wantStarted(name + " bbbb")
	})
	t.Run("reviews one at a time and the longest waiting first", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = two
		j := x.run()
		x.after(Settle)
		x.wantStarted(name + " aaaa")
		x.reviewed(j, nil)
		x.endTurn(j)
		x.poll()
		x.wantStarted(name+" aaaa", repo+"#8 bbbb")
	})
	t.Run("keeps the place for a review that overruns", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = two
		j := x.run()
		if s := x.after(Overdue - time.Minute); len(x.review(s, name, head).Unmet) != 0 {
			t.Fatal("reported before it was overdue")
		}
		s := x.after(time.Minute)
		x.wantStarted(name + " aaaa")
		if got := x.review(s, name, head).Unmet; len(got) == 0 || !strings.Contains(got[0], "still running") {
			t.Fatalf("an overdue review reports %q", got)
		}
		x.dead[j.Session] = true
		x.poll()
		x.wantStarted(name+" aaaa", repo+"#8 bbbb")
	})
	t.Run("reviews a head once", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = slices.Clone(one)
		j := x.run()
		x.dead[j.Session] = true
		x.after(Settle)
		x.after(Settle)
		x.wantStarted(name + " aaaa")
		x.open[0].head = head2
		x.poll()
		x.after(Settle)
		x.wantStarted(name+" aaaa", name+" bbbb")
		x.dead[x.started[1].Session] = true
		x.open[0].head = head
		x.poll()
		x.after(Settle)
		x.wantStarted(name+" aaaa", name+" bbbb")
	})
	for _, p := range []availability.Provider{availability.Claude, availability.Codex} {
		t.Run("waits while "+string(p)+" is held", func(t *testing.T) {
			t.Parallel()
			x := newWorld(t)
			x.open = one
			if err := availability.Hold(env.From(x.ctx), p, availability.State{Reason: availability.Disabled}, x.now); err != nil {
				t.Fatal(err)
			}
			x.poll()
			x.after(Settle)
			x.wantStarted()
			if err := availability.Clear(env.From(x.ctx), p); err != nil {
				t.Fatal(err)
			}
			x.poll()
			x.wantStarted(name + " aaaa")
		})
	}
	t.Run("reports a preparation that failed until one works", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		x.prepare = func(Job) error { return errors.New("no Emacs server") }
		x.poll()
		for _, wait := range []time.Duration{Settle, time.Minute} {
			text, reported := x.after(wait).Status()
			if !reported || !strings.Contains(text, name) || !strings.Contains(text, "no Emacs server") {
				t.Fatalf("status after a preparation failed: %v, %q", reported, text)
			}
		}
		x.wantStarted()
		x.prepare = nil
		if _, reported := x.after(Settle).Status(); reported {
			t.Fatal("still reported once a preparation worked")
		}
		x.wantStarted(name + " aaaa")
	})
	t.Run("stops reporting a failed preparation of a head since replaced", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = slices.Clone(one)
		x.prepare = func(Job) error { return errors.New("the head moved") }
		x.poll()
		if _, reported := x.after(Settle).Status(); !reported {
			t.Fatal("not reported while it is the head")
		}
		x.open[0].head = head2
		if _, reported := x.poll().Status(); reported {
			t.Fatal("still reported at the new head")
		}
	})
	t.Run("goes on to the next request after a preparation that failed", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = two
		x.prepare = func(j Job) error {
			if j.Number == 7 {
				return errors.New("no merge base")
			}
			return nil
		}
		x.poll()
		x.after(Settle)
		x.wantStarted()
		x.after(time.Minute)
		x.wantStarted(repo + "#8 bbbb")
	})
	for how, command := range map[string]func(*world) error{
		"turned off": func(x *world) error { _, err := Switch(x.ctx, true); return err },
		"dismissed":  func(x *world) error { return Dismiss(x.ctx, name) },
	} {
		t.Run("starts nothing where it is "+how+" while a review is prepared", func(t *testing.T) {
			t.Parallel()
			x := newWorld(t)
			x.open = one
			x.prepare = func(Job) error { return command(x) }
			x.poll()
			s := x.after(Settle)
			x.wantStarted()
			if text, reported := s.Status(); reported || strings.Contains(text, "running") {
				t.Fatalf("status is %v, %q with no session started", reported, text)
			}
			if how != "turned off" {
				return
			}
			x.prepare = nil
			if _, err := Switch(x.ctx, false); err != nil {
				t.Fatal(err)
			}
			x.poll()
			x.wantStarted(name + " aaaa")
		})
	}
	t.Run("names the earlier sessions to end before a review is prepared", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = two
		j := x.run()
		if len(j.Earlier) != 0 {
			t.Fatalf("the first review names %q", j.Earlier)
		}
		x.reviewed(j, nil)
		x.endTurn(j)
		x.poll()
		if got := x.started[1].Earlier; !slices.Equal(got, []string{j.Session}) {
			t.Fatalf("the second review names %q, want %q alone", got, j.Session)
		}
	})
	t.Run("stops listing a request that is withdrawn", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		if text, _ := x.poll().Status(); !strings.Contains(text, name+" aaaaaaaaaaaa waiting") {
			t.Fatalf("status is %q while it waits", text)
		}
		x.open = nil
		if text, _ := x.poll().Status(); text != "on\n" {
			t.Fatalf("status is %q once it is withdrawn", text)
		}
	})
	t.Run("lists a review that runs or fell short after its request is withdrawn", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		j := x.run()
		x.open = nil
		if text, _ := x.poll().Status(); !strings.Contains(text, "running") {
			t.Fatalf("status is %q while it runs", text)
		}
		x.dead[j.Session] = true
		if text, reported := x.after(startGrace).Status(); !reported || !strings.Contains(text, name) {
			t.Fatalf("status is %v, %q once it fell short", reported, text)
		}
	})
	t.Run("skips a directory that is no repository", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t, "ngrok-private/empty")
		x.open = append(slices.Clone(one), request{repo: "ngrok-private/empty", number: 1, head: head2})
		if err := os.MkdirAll(filepath.Join(env.From(x.ctx).Get("HOME"), "git", "github.com", "ngrok-private", "empty"), 0o700); err != nil {
			t.Fatal(err)
		}
		x.run()
		x.wantStarted(name + " aaaa")
	})
	t.Run("reviews the others where one clone cannot be read, and names it", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t, "ngrok-private/broken")
		x.open = append(slices.Clone(one), request{repo: "ngrok-private/broken", number: 1, head: head2})
		x.clone("ngrok-private/broken", "")
		for range 2 {
			if _, err := x.w.Poll(x.ctx); err == nil || !strings.Contains(err.Error(), "ngrok-private/broken") {
				t.Fatalf("Poll = %v, want an error naming the clone", err)
			}
			x.now = x.now.Add(Settle)
		}
		x.wantStarted(name + " aaaa")
	})
	t.Run("does not start again after a spawn that failed", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		x.spawnErr = errors.New("emacsclient timed out")
		x.poll()
		x.now = x.now.Add(Settle)
		if _, err := x.w.Poll(x.ctx); err == nil {
			t.Fatal("Poll reported no error for a spawn that failed")
		}
		x.dead[x.started[0].Session] = true
		s := x.after(Settle)
		x.wantStarted(name + " aaaa")
		if got := strings.Join(x.review(s, name, head).Unmet, "; "); !strings.Contains(got, "emacsclient timed out") {
			t.Fatalf("reports %q, want the spawn's error", got)
		}
	})
	t.Run("shows a crash after the claim as an unfinished review", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = one
		x.w.Spawn = func(_ context.Context, j Job, _ Ready) (string, error) {
			s, err := Read(env.From(x.ctx))
			if err != nil {
				t.Error(err)
			}
			if got := x.review(s, name, head).Session; got != j.Session {
				t.Errorf("claimed for session %q before starting %q", got, j.Session)
			}
			panic("crash")
		}
		x.poll()
		x.now = x.now.Add(Settle)
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no session was spawned")
				}
			}()
			_, _ = x.w.Poll(x.ctx)
		}()
		s, err := Read(env.From(x.ctx))
		if err != nil {
			t.Fatal(err)
		}
		x.dead[x.review(s, name, head).Session] = true
		x.w.Spawn = func(context.Context, Job, Ready) (string, error) {
			t.Error("a second session was started")
			return "", nil
		}
		if s := x.after(Settle); len(x.review(s, name, head).Unmet) == 0 {
			t.Fatal("a review that crashed is not reported")
		}
	})
	t.Run("fails and says so when GitHub refuses the login", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.refuse = true
		if _, err := x.w.Poll(x.ctx); err == nil {
			t.Fatal("Poll reported no error")
		}
		s, err := Read(env.From(x.ctx))
		if err != nil {
			t.Fatal(err)
		}
		if _, reported := s.Status(); !reported {
			t.Fatal("a refused login is not reported")
		}
	})
}

func TestSwitch(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.open = []request{{repo: repo, number: 7, head: head}, {repo: repo, number: 8, head: head2}}
	j := x.run()
	s, err := Switch(x.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := s.Status(); !strings.Contains(text, "off") || !strings.Contains(text, "running") || !strings.Contains(text, "*aaaa*") {
		t.Fatalf("switched off with a review running, status is %q", text)
	}
	x.asked = nil
	x.reviewed(j, nil)
	x.endTurn(j)
	if s := x.after(Settle); x.review(s, name, head).Outcome != Complete {
		t.Fatal("a review running when the watcher was switched off was not judged")
	}
	x.wantStarted(name + " aaaa")
	if len(x.asked) != 0 {
		t.Fatalf("asked GitHub %d times while off", len(x.asked))
	}
	if err := x.w.Retry(x.ctx, name); err == nil {
		t.Fatal("Retry worked while off")
	}
	if _, err := Switch(x.ctx, false); err != nil {
		t.Fatal(err)
	}
	x.poll()
	x.wantStarted(name+" aaaa", repo+"#8 bbbb")
}

func TestRetry(t *testing.T) {
	t.Parallel()
	t.Run("starts a review that fell short again, and no other", retryShort)
	t.Run("refuses a review nothing requests any more", retryWithdrawn)
	t.Run("takes a request whose clone the last poll could not read", retryUnread)
	t.Run("leaves one session of a review that is starting", retryStarting)
}

func retryShort(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.open = []request{{repo: repo, number: 7, head: head}}
	j := x.run()
	x.after(Overdue)
	if err := x.w.Retry(x.ctx, name); err == nil {
		t.Fatal("Retry worked while the review's process lives")
	}
	x.dead[j.Session] = true
	x.poll()
	if err := x.w.Retry(x.ctx, "ngrok-private/agent#8"); err == nil {
		t.Fatal("Retry worked on a pull request never seen")
	}
	if err := x.w.Retry(x.ctx, "NGROK-private/agent#7"); err != nil {
		t.Fatal(err)
	}
	x.poll()
	x.wantStarted(name+" aaaa", name+" aaaa")
	if x.started[0].Session == x.started[1].Session {
		t.Fatal("the retry reused the first session's ID")
	}
	x.reviewed(x.started[1], nil)
	x.endTurn(x.started[1])
	x.poll()
	x.dead[x.started[1].Session] = true
	if err := x.w.Retry(x.ctx, name); err == nil {
		t.Fatal("Retry worked on a complete review")
	}
}

func retryUnread(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.open = []request{{repo: repo, number: 7, head: head}}
	j := x.run()
	x.dead[j.Session] = true
	x.after(startGrace)
	url := "https://github.com/" + repo + ".git"
	x.clone(repo, "")
	if _, err := x.w.Poll(x.ctx); err == nil {
		t.Fatal("Poll read the clone")
	}
	if err := x.w.Retry(x.ctx, name); err != nil {
		t.Fatalf("Retry = %v", err)
	}
	if _, err := x.w.Poll(x.ctx); err == nil {
		t.Fatal("Poll read the clone")
	}
	x.wantStarted(name + " aaaa")
	x.clone(repo, url)
	x.poll()
	x.wantStarted(name+" aaaa", name+" aaaa")
}

// retryWithdrawn retries a review no poll would start again.
func retryWithdrawn(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.open = []request{{repo: repo, number: 7, head: head}}
	j := x.run()
	x.open = nil
	x.dead[j.Session] = true
	x.after(startGrace)
	if err := x.w.Retry(x.ctx, name); err == nil || !strings.Contains(err.Error(), "review-watch dismiss") {
		t.Fatalf("Retry = %v, want a refusal that names dismiss", err)
	}
	if text, reported := x.poll().Status(); !reported || !strings.Contains(text, name) {
		t.Fatalf("status is %v, %q after the refused retry, want the review that fell short", reported, text)
	}
}

// retryStarting retries a review whose session has no process yet. Each
// must leave one session at most.
func retryStarting(t *testing.T) {
	t.Parallel()
	for when, wait := range map[string]time.Duration{"just claimed": 0, "slow to prepare": startGrace} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			x := newWorld(t)
			x.open = []request{{repo: repo, number: 7, head: head}}
			x.w.Alive = func(session string) (bool, error) {
				return slices.ContainsFunc(x.started, func(j Job) bool { return j.Session == session }), nil
			}
			var retried error
			x.prepare = func(Job) error {
				x.now = x.now.Add(wait)
				retried = x.w.Retry(x.ctx, name)
				return nil
			}
			x.poll()
			x.after(Settle)
			if refused := retried != nil; refused != (wait < startGrace) {
				t.Fatalf("Retry = %v", retried)
			}
			x.prepare = nil
			x.poll()
			x.wantStarted(name + " aaaa")
		})
	}
	t.Run("just spawned after a slow preparation", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		x.w.Alive = func(string) (bool, error) { return false, nil }
		x.prepare = func(Job) error { x.now = x.now.Add(startGrace); return nil }
		x.run()
		if err := x.w.Retry(x.ctx, name); err == nil {
			t.Fatal("Retry worked before the session had time to show as a process")
		}
		if s := x.poll(); x.review(s, name, head).Gone {
			t.Fatal("taken for gone before it had time to show as a process")
		}
	})
}

func TestDismiss(t *testing.T) {
	t.Parallel()
	x := newWorld(t)
	x.open = []request{{repo: repo, number: 7, head: head}, {repo: repo, number: 8, head: head2}}
	x.run()
	if _, reported := x.after(Overdue).Status(); !reported {
		t.Fatal("an overdue review is not reported")
	}
	if err := Dismiss(x.ctx, name); err != nil {
		t.Fatal(err)
	}
	if _, reported := x.poll().Status(); reported {
		t.Fatal("a dismissed review is still reported")
	}
	x.wantStarted(name+" aaaa", repo+"#8 bbbb")

	x.open = []request{{repo: repo, number: 9, head: head}}
	x.dead[x.started[1].Session] = true
	x.poll()
	if err := Dismiss(x.ctx, repo+"#9"); err != nil {
		t.Fatal(err)
	}
	x.after(Settle)
	x.wantStarted(name+" aaaa", repo+"#8 bbbb")
}

// TestWatchLoud holds each condition of a complete review to a report of
// its own, naming what is missing.
func TestWatchLoud(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*record.Range, *record.PR)
		want   string // the report, or "" for a complete review
		notes  []string
	}{
		{name: "complete"},
		{name: "reviewed at another head alone", want: "no review recorded for aaaaaaaaaaaa",
			change: func(r *record.Range, _ *record.PR) { r.Head = head2 }},
		{name: "no Codex round", want: "no Codex general review recorded",
			change: func(r *record.Range, _ *record.PR) { r.Rounds[0].Reviewer = "adversarial" }},
		{name: "a Codex round with no model", want: "no Codex general review recorded",
			change: func(r *record.Range, _ *record.PR) { r.Rounds[0].Model = "" }},
		{name: "no red-check evidence", want: "no red-check evidence",
			change: func(r *record.Range, _ *record.PR) { r.Rounds[0].RedCheck = "absent" }},
		{name: "a review recorded before this one was claimed", want: "no Codex general review recorded",
			change: func(r *record.Range, _ *record.PR) { r.Rounds[0].At = r.Rounds[0].At.Add(-time.Minute) }},
		{name: "a finding still open", want: "F2 not settled",
			change: func(r *record.Range, _ *record.PR) { r.Findings[1].State, r.Findings[1].Reason = record.Open, "" }},
		{name: "a proposed finding not drafted", want: "F1 proposed but not drafted",
			change: func(_ *record.Range, p *record.PR) { p.Threads = nil }},
		{name: "findings the operator has to place or settle",
			notes: []string{"F1 is proposed but names no line to comment on", "F2 is left for you"},
			change: func(r *record.Range, p *record.PR) {
				r.Findings[0].Path, r.Findings[0].Line, r.Findings[0].EndLine, r.Findings[0].Side = "", 0, 0, ""
				r.Findings[1].State = record.Operator
				p.Threads = nil
			}},
	} {
		for _, end := range []string{"idle", "process gone"} {
			t.Run(c.name+", "+end, func(t *testing.T) {
				t.Parallel()
				x := newWorld(t)
				x.open = []request{{repo: repo, number: 7, head: head}}
				j := x.run()
				x.reviewed(j, c.change)
				var s *State
				if end == "idle" {
					x.endTurn(j)
					if _, reported := x.poll().Status(); reported {
						t.Fatal("reported while its session may still carry on")
					}
					s = x.after(Idle)
				} else {
					x.dead[j.Session] = true
					s = x.after(startGrace)
				}
				r := x.review(s, name, head)
				text, reported := s.Status()
				if c.want == "" {
					if r.Outcome != Complete || reported || !slices.Equal(r.Notes, c.notes) {
						t.Fatalf("outcome %q, reported %v %q, notes %q; want complete with notes %q", r.Outcome, reported, r.Unmet, r.Notes, c.notes)
					}
					for _, note := range c.notes {
						if !strings.Contains(text, note) {
							t.Errorf("status %q does not give the note %q", text, note)
						}
					}
					return
				}
				if !reported || !slices.Equal(r.Unmet, []string{c.want}) {
					t.Fatalf("reported %v %q, want %q alone", reported, r.Unmet, c.want)
				}
				for _, part := range []string{name, c.want, "*aaaa*"} {
					if !strings.Contains(text, part) {
						t.Errorf("status %q does not name %q", text, part)
					}
				}
			})
		}
	}
	t.Run("a review that could not be prepared", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		x.prepare = func(Job) error { return errors.New("no Emacs server") }
		x.poll()
		text, reported := x.after(Settle).Status()
		if !reported || !strings.Contains(text, name) || !strings.Contains(text, "no Emacs server") {
			t.Fatalf("reported %v %q, want the pull request and the reason", reported, text)
		}
	})
	t.Run("a poll that hangs ends before systemd stops it", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		began := time.Now()
		var deadline time.Time
		prepare := x.w.Prepare
		x.w.Prepare = func(ctx context.Context, j Job) (Ready, error) {
			deadline, _ = ctx.Deadline()
			return prepare(ctx, j)
		}
		x.run()
		// The unit's TimeoutStartSec, 15 minutes, starts before the poll.
		if deadline.IsZero() || deadline.Sub(began) >= 15*time.Minute {
			t.Errorf("the poll that began at %v has the deadline %v", began, deadline)
		}
	})
	t.Run("a session that could not be started", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		x.spawnErr = errors.New("emacsclient timed out")
		x.poll()
		x.now = x.now.Add(Settle)
		if _, err := x.w.Poll(x.ctx); err == nil {
			t.Fatal("Poll reported no error")
		}
		x.dead[x.started[0].Session] = true
		text, reported := x.after(Settle).Status()
		if !reported || !strings.Contains(text, name) || !strings.Contains(text, "emacsclient timed out") {
			t.Fatalf("reported %v %q, want the pull request and the reason", reported, text)
		}
	})
	t.Run("a turn ended before the last round is not the end", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		j := x.run()
		x.endTurn(j)
		x.now = x.now.Add(time.Minute)
		x.reviewed(j, nil)
		if r := x.review(x.poll(), name, head); r.Outcome != "" {
			t.Fatalf("outcome %q before the session ended its turn", r.Outcome)
		}
		x.endTurn(Job{Session: "another"})
		if r := x.review(x.poll(), name, head); r.Outcome != "" {
			t.Fatalf("outcome %q when another session ended its turn", r.Outcome)
		}
		x.endTurn(j)
		if r := x.review(x.poll(), name, head); r.Outcome != Complete {
			t.Fatalf("outcome %q once it had, want complete", r.Outcome)
		}
	})
	t.Run("a complete review stays so when its drafts are gone", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		j := x.run()
		x.reviewed(j, nil)
		x.endTurn(j)
		x.poll()
		x.reviewed(j, func(_ *record.Range, p *record.PR) { p.Threads = nil })
		x.dead[j.Session] = true
		if _, reported := x.after(Overdue).Status(); reported {
			t.Fatal("reported once its drafts were submitted")
		}
	})
	t.Run("a failed review of a head since replaced is not reported", func(t *testing.T) {
		t.Parallel()
		x := newWorld(t)
		x.open = []request{{repo: repo, number: 7, head: head}}
		j := x.run()
		x.open[0].head = head2
		if _, reported := x.after(Overdue).Status(); !reported {
			t.Fatal("not reported while it keeps the place")
		}
		x.dead[j.Session] = true
		s := x.poll()
		if _, reported := s.Status(); reported || len(x.review(s, name, head).Unmet) == 0 {
			t.Fatalf("reported %v, want a failure recorded and not reported", reported)
		}
	})
}
