// Package reviewwatch starts a review of each pull request that requests
// the operator's, one at a time, and reports each that fell short. It calls
// no model itself: a poll reads GitHub and starts at most one session, which
// can only draft comments (prcli.DraftOnlyEnv).
package reviewwatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/availability"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
	"github.com/wesnel/agent-tools/internal/repos"
	"github.com/wesnel/agent-tools/internal/uuid"
)

const (
	// Settle is how long a head must stand before its review starts, so
	// that no review is spent on one about to be replaced.
	Settle = 10 * time.Minute
	// Overdue is how long a review may take before it is reported.
	Overdue = 2 * time.Hour
	// Idle is how long after its last turn an unfinished review is
	// reported.
	Idle = 30 * time.Minute
	// startGrace is how long a session may take to show as a process.
	startGrace = 5 * time.Minute
	// pollTimeout ends a poll that hangs, so that it is reported. It is
	// shorter than the TimeoutStartSec of the review-watch unit, at which
	// systemd kills the poll before it can say why.
	pollTimeout = 14 * time.Minute
)

// Job is a review to start.
type Job struct {
	Repo    string
	Number  int
	Head    string
	Session string // the ID the session is to have
	Clone   string // the operator's clone of Repo
	// Earlier are the sessions of reviews that no longer hold the place.
	// They started in the worktree this one is to have.
	Earlier []string
}

// Watcher is what a poll needs from outside itself.
type Watcher struct {
	Config Config
	Now    func() time.Time
	// Prepare ends j's earlier sessions and makes ready what its own needs.
	// Where it fails no session has started, so the head waits its turn
	// again.
	Prepare func(ctx context.Context, j Job) (Ready, error)
	// Spawn starts j's session and returns its buffer. Where it fails a
	// session may have started all the same.
	Spawn func(ctx context.Context, j Job, r Ready) (buffer string, err error)
	// Alive is whether the session has a process left.
	Alive func(session string) (bool, error)
}

// Ready is what Prepare made: the worktree the session starts in, and the
// merge base its review starts from.
type Ready struct{ Worktree, Base string }

// Poll judges the running review, reads the open review requests and starts
// at most one review. It returns the State it left; an error is in its
// Fault too.
func (w Watcher) Poll(ctx context.Context) (*State, error) {
	limited, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	return Polled(ctx, w.poll(limited))
}

// Polled records how a poll ended, pollErr being nil where it worked, and
// returns the State it left and pollErr. A poll that fails before there is
// a Watcher is recorded with it too.
func Polled(ctx context.Context, pollErr error) (*State, error) {
	s, err := update(env.From(ctx), func(s *State) error {
		s.Fault = ""
		if pollErr != nil {
			s.Fault = pollErr.Error()
		}
		return nil
	})
	return s, errors.Join(pollErr, err)
}

func (w Watcher) poll(ctx context.Context) error {
	e := env.From(ctx)
	s, err := update(e, func(s *State) error { return w.judge(e, s) })
	if err != nil || s.Off {
		return err
	}
	open, err := requests(ctx, w.Config)
	if err != nil {
		return err
	}
	clones, cloneErr := clonesOf(ctx, open)
	ready, err := w.available(e)
	if err != nil {
		return errors.Join(cloneErr, err)
	}
	var job *Job
	_, err = update(e, func(s *State) error {
		for _, p := range s.PRs {
			p.Requested = false
		}
		for _, r := range open {
			if s.PRs[key(r.repo, r.number)] != nil || clones[strings.ToLower(r.repo)] != "" {
				s.see(r, w.Now())
			}
		}
		if _, _, busy := s.running(); s.Off || !ready || busy != nil {
			return nil
		}
		if p := s.next(w.Now(), clones); p != nil {
			job = &Job{Repo: p.Repo, Number: p.Number, Head: p.Head, Session: uuid.New(),
				Clone: clones[strings.ToLower(p.Repo)], Earlier: s.sessions()}
			p.Reviews[p.Head] = &Review{Session: job.Session, Claimed: w.Now()}
			p.Failed = ""
		}
		return nil
	})
	if err == nil && job != nil {
		err = w.start(ctx, *job)
	}
	return errors.Join(cloneErr, err)
}

// next is the first requested pull request that has a clone in clones, and
// whose head has settled and has no review, or nil.
func (s *State) next(now time.Time, clones map[string]string) *PR {
	for _, p := range s.sorted() {
		if p.Requested && clones[strings.ToLower(p.Repo)] != "" && p.Reviews[p.Head] == nil && now.Sub(p.Since) >= Settle {
			return p
		}
	}
	return nil
}

// sessions is the session of every review.
func (s *State) sessions() []string {
	var ids []string
	for _, p := range s.PRs {
		for _, r := range p.Reviews {
			if r.Session != "" {
				ids = append(ids, r.Session)
			}
		}
	}
	return ids
}

// see records r's head, and one the operator had reviewed before the
// watcher first saw the pull request as needing no review.
func (s *State) see(r found, now time.Time) {
	p := s.PRs[key(r.repo, r.number)]
	if p == nil {
		p = &PR{Repo: r.repo, Number: r.number, Reviews: map[string]*Review{}}
		s.PRs[p.key()] = p
		if r.reviewed {
			p.Reviews[r.head] = &Review{Outcome: Skipped}
		}
	}
	p.Requested = true
	if p.Head != r.head {
		p.Head, p.Since, p.Failed = r.head, now, ""
	}
}

// start starts j's session, whose review is claimed.
func (w Watcher) start(ctx context.Context, j Job) error {
	e := env.From(ctx)
	// change alters j's review, unless a command settled it meanwhile.
	change := func(f func(*State, *PR, *Review)) error {
		_, err := update(e, func(s *State) error {
			p := s.PRs[key(j.Repo, j.Number)]
			if r := p.Reviews[j.Head]; r != nil && r.Session == j.Session && r.holds() {
				f(s, p, r)
			}
			return nil
		})
		return err
	}
	ready, err := w.Prepare(ctx, j)
	if err != nil {
		// Behind the other requests, so that one that always fails does
		// not keep them from starting.
		return change(func(_ *State, p *PR, _ *Review) {
			delete(p.Reviews, j.Head)
			p.Since, p.Failed = w.Now(), err.Error()
		})
	}
	// Preparing takes long enough for a command to have come in between.
	wanted := false
	if err := change(func(s *State, p *PR, r *Review) {
		if s.Off {
			delete(p.Reviews, j.Head)
			return
		}
		wanted, r.Claimed = true, w.Now()
	}); err != nil || !wanted {
		return err
	}
	buffer, err := w.Spawn(ctx, j, ready)
	saved := change(func(_ *State, _ *PR, r *Review) {
		r.Buffer = buffer
		if err != nil {
			r.StartError = err.Error()
		}
	})
	if err != nil {
		err = fmt.Errorf("starting the review of %s#%d: %w", j.Repo, j.Number, err)
	}
	return errors.Join(err, saved)
}

// available is whether both providers a review calls can take one: Claude
// runs the session and its focused reviewers, Codex the general review.
func (w Watcher) available(e env.Env) (bool, error) {
	for _, p := range []availability.Provider{availability.Claude, availability.Codex} {
		held, err := availability.Check(e, p, w.Now())
		if err != nil {
			return false, err
		}
		if held.Active(w.Now()) {
			return false, nil
		}
	}
	return true, nil
}

// clonesOf is the clone of each request's repository, by its name in lower
// case, or "" where there is none. One it cannot read is "" too, and in err.
func clonesOf(ctx context.Context, open []found) (clones map[string]string, err error) {
	clones = map[string]string{}
	for _, r := range open {
		k := strings.ToLower(r.repo)
		if _, ok := clones[k]; ok {
			continue
		}
		clone, cloneErr := cloneOf(ctx, r.repo)
		if cloneErr != nil {
			err = errors.Join(err, fmt.Errorf("reading the clone of %s: %w", r.repo, cloneErr))
		}
		clones[k] = clone
	}
	return clones, err
}

// cloneOf is the operator's clone of slug, ~/git/github.com/OWNER/NAME, or
// "" where there is none with a remote that is slug.
func cloneOf(ctx context.Context, slug string) (string, error) {
	dir := filepath.Join(env.From(ctx).Get("HOME"), "git", "github.com", filepath.FromSlash(slug))
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	remotes, err := repos.Remotes(git.At(ctx, dir))
	if err != nil {
		return "", err
	}
	for _, remote := range remotes {
		if strings.EqualFold(remote, slug) {
			return dir, nil
		}
	}
	return "", nil
}

// Retry forgets the review of name's head, so that a later poll starts it
// again.
func (w Watcher) Retry(ctx context.Context, name string) error {
	return change(ctx, name, func(s *State, p *PR) error {
		if s.Off {
			return refusal.New("the watcher is off; run `review-watch on` first")
		}
		if !p.Requested {
			return refusal.New("%s no longer requests you, so it would get no new review; `review-watch dismiss %s` stops reporting the last one", p, p)
		}
		r := p.Reviews[p.Head]
		switch {
		case r == nil:
			return refusal.New("%s has had no review at %s yet; the watcher will start one", p, p.Head[:12])
		case r.Outcome == Complete:
			return refusal.New("the review of %s at %s is complete", p, p.Head[:12])
		case r.Session != "" && w.Now().Sub(r.Claimed) < startGrace:
			return refusal.New("the review of %s is only starting; try again in %d minutes", p, int(startGrace.Minutes()))
		case r.Session != "":
			alive, err := w.Alive(r.Session)
			if err != nil {
				return err
			}
			if alive {
				return refusal.New("the session reviewing %s still runs; end it first, in Emacs buffer %s", p, r.Buffer)
			}
		}
		delete(p.Reviews, p.Head)
		return nil
	})
}

// Dismiss settles name's reviews, and its head, without another review.
func Dismiss(ctx context.Context, name string) error {
	return change(ctx, name, func(_ *State, p *PR) error {
		if p.Reviews[p.Head] == nil {
			p.Reviews[p.Head] = &Review{}
		}
		for _, r := range p.Reviews {
			if r.Outcome == "" {
				r.Outcome = Dismissed
			}
		}
		return nil
	})
}

// change alters the pull request name names.
func change(ctx context.Context, name string, f func(*State, *PR) error) error {
	k, err := parsePR(name)
	if err != nil {
		return err
	}
	_, err = update(env.From(ctx), func(s *State) error {
		if s.PRs[k] == nil {
			return refusal.New("the watcher has not seen %s; `review-watch status` lists the pull requests that request you", name)
		}
		return f(s, s.PRs[k])
	})
	return err
}

// Switch turns the watcher on or off, until it is switched again.
func Switch(ctx context.Context, off bool) (*State, error) {
	return update(env.From(ctx), func(s *State) error {
		s.Off = off
		return nil
	})
}

// TurnEnded records that session ended a turn at now.
func TurnEnded(ctx context.Context, session string, now time.Time) error {
	_, err := update(env.From(ctx), func(s *State) error {
		for _, p := range s.PRs {
			for _, r := range p.Reviews {
				if r.Session == session {
					r.TurnEnded = now
				}
			}
		}
		return nil
	})
	return err
}
