package reviewwatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/hostpaths"
	"github.com/wesnel/agent-tools/internal/record"
	"github.com/wesnel/agent-tools/internal/refusal"
)

// State is what the watcher remembers between polls.
type State struct {
	Off bool `json:"off,omitempty"`
	// Fault is why the last poll failed, or "".
	Fault string `json:"fault,omitempty"`
	// PRs are the pull requests seen, by PR.key.
	PRs map[string]*PR `json:"prs,omitempty"`
}

// PR is a pull request seen requesting the operator.
type PR struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	// Since is when Head was first seen as its head, or was last put behind
	// the other requests because its review could not be prepared.
	Since time.Time `json:"since"`
	// Requested is whether the last poll that read GitHub found it still
	// requesting the operator.
	Requested bool `json:"requested,omitempty"`
	// Failed is why Head's review could not be prepared the last time, or "".
	Failed string `json:"failed,omitempty"`
	// Reviews are its reviews by head commit, one at most for each.
	Reviews map[string]*Review `json:"reviews,omitempty"`
}

// Outcome is how a review was settled for good; "" is not yet.
type Outcome string

const (
	// Complete is a review whose records met every condition once.
	Complete Outcome = "complete"
	// Skipped is a head that needs no review: the operator had already
	// submitted one when the watcher first saw the pull request.
	Skipped Outcome = "skipped"
	// Dismissed is the operator's word that a head needs nothing more.
	Dismissed Outcome = "dismissed"
)

// Review is one head's review. It is claimed, and saved, before its session
// starts, so a crash in between shows as a review with no process and never
// starts a second session.
type Review struct {
	Session string `json:"session,omitempty"`
	Buffer  string `json:"buffer,omitempty"`
	// Claimed is when it was claimed, and from its start on when its session
	// was started.
	Claimed time.Time `json:"claimed,omitzero"`
	// TurnEnded is when the session last ended a turn leaving nothing
	// running in the background.
	TurnEnded time.Time `json:"turnEnded,omitzero"`
	Outcome   Outcome   `json:"outcome,omitempty"`
	// Gone is whether the session's process was seen to have ended.
	Gone bool `json:"gone,omitempty"`
	// StartError is what starting the session failed with.
	StartError string `json:"startError,omitempty"`
	// Unmet is why the review is reported: each condition of a complete
	// review it does not meet. Empty while there is nothing to report.
	Unmet []string `json:"unmet,omitempty"`
	// Notes are findings the operator has to place or settle.
	Notes []string `json:"notes,omitempty"`
}

// holds is whether r holds the one place a review can run in. One that
// overruns keeps it.
func (r *Review) holds() bool { return r.Outcome == "" && !r.Gone }

func (p *PR) key() string { return key(p.Repo, p.Number) }

func key(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

func (p *PR) String() string { return p.Repo + "#" + strconv.Itoa(p.Number) }

// parsePR reads OWNER/NAME#N as a key of State.PRs.
func parsePR(name string) (string, error) {
	repo, number, ok := strings.Cut(name, "#")
	owner, base, slash := strings.Cut(repo, "/")
	n, err := strconv.Atoi(number)
	if !ok || !slash || !record.ValidName(owner) || !record.ValidName(base) || err != nil || n <= 0 {
		return "", refusal.New("%q does not name a pull request; write it as OWNER/NAME#N", name)
	}
	return key(repo, n), nil
}

// sorted is the pull requests, the head that has waited longest first.
func (s *State) sorted() []*PR {
	prs := make([]*PR, 0, len(s.PRs))
	for _, p := range s.PRs {
		prs = append(prs, p)
	}
	slices.SortFunc(prs, func(a, b *PR) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.key(), b.key())
	})
	return prs
}

// running is the review that holds the one place, with its pull request and
// head, or nils.
func (s *State) running() (*PR, string, *Review) {
	for _, p := range s.sorted() {
		for head, r := range p.Reviews {
			if r.holds() {
				return p, head, r
			}
		}
	}
	return nil, "", nil
}

// file is where e's watcher keeps its State.
func file(e env.Env) string {
	return filepath.Join(hostpaths.StateHome(e), "agent-tools", "review-watch", "state.json")
}

// Read is e's State as last saved.
func Read(e env.Env) (*State, error) {
	s := &State{}
	data, err := os.ReadFile(file(e))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, s); err != nil {
			return nil, fmt.Errorf("reading %s: %w", file(e), err)
		}
	}
	if s.PRs == nil {
		s.PRs = map[string]*PR{}
	}
	for _, p := range s.PRs {
		if p.Reviews == nil {
			p.Reviews = map[string]*Review{}
		}
	}
	return s, nil
}

// update changes e's State under its lock and saves it, unless change fails.
// change must not wait on anything: every other command waits for it.
func update(e env.Env, change func(*State) error) (*State, error) {
	path := file(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	s, err := Read(e)
	if err != nil {
		return nil, err
	}
	if err := change(s); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "state-*.tmp")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, err = temp.Write(append(data, '\n'))
	if err := errors.Join(err, temp.Close()); err != nil {
		return nil, err
	}
	return s, os.Rename(temp.Name(), path)
}
