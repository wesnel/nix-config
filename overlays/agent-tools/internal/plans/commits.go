package plans

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/gh"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/refusal"
)

var revisionPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// validLabel is whether repository is a commit's repository label: none,
// or an owner/name.
func validLabel(repository string) bool {
	return repository == "" || repositoryPattern.MatchString(repository)
}

// CommitIdentity resolves ref in top to the commit's full object ID, which
// is its identity, and its subject. Repository is only a label, which
// matching ignores: origin's GitHub owner/name where it has one, else
// localLabel's.
func CommitIdentity(ctx context.Context, top, ref string) (Event, error) {
	g := git.In(ctx)
	repository := ""
	if url, err := g.Run("-C", top, "remote", "get-url", "origin"); err == nil && repositoryPattern.MatchString(gh.Slug(url)) {
		repository = gh.Slug(url)
	} else if common, err := g.Run("-C", top, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		repository = localLabel(common)
	}
	revision, err := g.Run("-C", top, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return Event{}, err
	}
	if !revisionPattern.MatchString(revision) {
		return Event{}, refusal.New("git returned an invalid full revision")
	}
	subject, err := g.Run("-C", top, "show", "-s", "--format=%s", revision)
	return Event{Repository: repository, Revision: revision, Commit: subject, Worktree: top}, err
}

// labelPart is every character an owner or name of repositoryPattern takes.
const labelPart = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-"

// localLabel labels a repository with no GitHub origin local/NAME, NAME
// being the base name of its main checkout's top-level directory, the
// parent of common, its git common dir, or of a bare repository, common
// itself, with each character outside labelPart replaced by -. Every
// worktree of a repository so gives one label, and every label is an
// owner/name: an agent-plan that needs one refuses the whole log read at
// an event without, and keys rewrites by it.
func localLabel(common string) string {
	top := common
	if filepath.Base(common) == ".git" {
		top = filepath.Dir(common)
	}
	name := strings.Map(func(r rune) rune {
		if strings.ContainsRune(labelPart, r) {
			return r
		}
		return '-'
	}, filepath.Base(top))
	return "local/" + name
}

// CommitOptions selects exact associations; Item is local to Plan.
type CommitOptions struct{ Plan, Repository, Revision, Item string }

// CommitAssociation is a recorded identity and the commit it resolves to now.
type CommitAssociation struct {
	Plan             string `json:"plan"`
	File             string `json:"file"`
	Item             string `json:"item"`
	Repository       string `json:"repository"`
	Revision         string `json:"revision"`
	OriginalRevision string `json:"original_revision"`
	Subject          string `json:"subject"`
}

// CommitResolution follows aliases even when no plan associates the
// revision. Repository is the label asked with, if any.
type CommitResolution struct {
	Repository       string `json:"repository"`
	OriginalRevision string `json:"original_revision"`
	Revision         string `json:"revision"`
}

// ResolveCommit follows revision's rewrites; repository is only echoed.
func (c Config) ResolveCommit(repository, revision string) (CommitResolution, error) {
	if !validLabel(repository) || !revisionPattern.MatchString(revision) {
		return CommitResolution{}, refusal.New("resolve-commit needs --revision FULL-OID, and --repo, if given, as owner/name")
	}
	ps, _, err := c.Plans()
	if err != nil {
		return CommitResolution{}, err
	}
	a, err := commitAliases(ps)
	if err != nil {
		return CommitResolution{}, err
	}
	return CommitResolution{Repository: repository, OriginalRevision: revision, Revision: a.resolve(revision)}, nil
}

// Commits reads every host's logs. Legacy subject-only events are
// unresolved. o.Revision matches by object ID alone, whatever the labels;
// without it, o.Repository leaves out only associations labelled with
// another repository.
func (c Config) Commits(o CommitOptions) ([]CommitAssociation, error) {
	if o.Item != "" && o.Plan == "" {
		return nil, refusal.New("--item requires PLAN")
	}
	if !validLabel(o.Repository) {
		return nil, refusal.New("--repo needs owner/name")
	}
	if o.Revision != "" && !revisionPattern.MatchString(o.Revision) {
		return nil, refusal.New("--revision needs a full object ID")
	}
	plans, _, err := c.Plans()
	if err != nil {
		return nil, err
	}
	aliases, err := commitAliases(plans)
	if err != nil {
		return nil, err
	}
	selected := ""
	if o.Plan != "" {
		p, err := c.Open(o.Plan)
		if err != nil {
			return nil, err
		}
		selected = p.Name
	}
	out := []CommitAssociation{}
	seen := map[string]bool{}
	for _, p := range plans {
		if selected != "" && selected != p.Name {
			continue
		}
		associations, err := p.commitAssociations(o, aliases, seen)
		if err != nil {
			return nil, err
		}
		out = append(out, associations...)
	}
	return out, nil
}

// aliases maps a rewritten commit's object ID to its rewrite's. Object IDs
// name commits alone, so a rewrite logged with a repository label applies
// whatever label an association carries.
type aliases map[string]string

func commitAliases(plans []Plan) (aliases, error) {
	a := aliases{}
	for _, p := range plans {
		events, err := p.Events()
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			if e.Kind != "commit-rewritten" {
				continue
			}
			if !validLabel(e.Repository) || !revisionPattern.MatchString(e.Revision) || !revisionPattern.MatchString(e.OldRevision) {
				return nil, fmt.Errorf("invalid rewrite identity in %s", p.log())
			}
			if err := a.add(e.OldRevision, e.Revision); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func (a aliases) add(old, revision string) error {
	if previous := a[old]; previous != "" && previous != revision {
		return refusal.New("conflicting rewrites of %s", old)
	}
	a[old] = revision
	seen := map[string]bool{}
	for at := old; at != ""; at = a[at] {
		if seen[at] {
			return refusal.New("cyclic commit rewrites through %s", old)
		}
		seen[at] = true
	}
	return nil
}

func (a aliases) resolve(revision string) string {
	for a[revision] != "" {
		revision = a[revision]
	}
	return revision
}

// RecordRewrites appends aliases to this host's located plan, once each.
// Readable plans of every host share the aliases; mirrored logs are never
// edited. repository is the label the events carry, if any.
func (c Config) RecordRewrites(ctx context.Context, session, top, repository string, rewrites map[string]string, now time.Time) error {
	if !validLabel(repository) {
		return refusal.New("a rewrite's repository label, if any, is an owner/name")
	}
	all, err := c.Commits(CommitOptions{})
	if err != nil {
		return err
	}
	ps, _, err := c.Plans()
	if err != nil {
		return err
	}
	a, err := commitAliases(ps)
	if err != nil {
		return err
	}
	affected, holder := rewriteHolder(ps, all, a, rewrites)
	if !affected {
		return nil
	}
	var old []string
	for from, to := range rewrites {
		if !revisionPattern.MatchString(from) || !revisionPattern.MatchString(to) {
			return refusal.New("rewrites need full object IDs")
		}
		if from == to {
			continue
		}
		if err := a.add(from, to); err != nil {
			return err
		}
		old = append(old, from)
	}
	if len(old) == 0 {
		return nil
	}
	sort.Strings(old)
	// The rewrites go with a commit they move, in a plan of this host's;
	// only when no such plan holds one do they go to the session's plan.
	// The signing pass runs outside any session, often in a main checkout,
	// where Locate finds nothing.
	var p Plan
	var part string
	ok := holder != nil
	if ok {
		p = *holder
	} else {
		p, part, ok = c.Locate(ctx, session, top)
	}
	if !ok {
		p, part, _, err = c.unplanned(ctx, session, top, now)
		if err != nil {
			return err
		}
	}
	return p.withLock(func(l *lockedPlan) error {
		return l.recordRewrites(part, top, repository, old, rewrites, now)
	})
}

func (p Plan) commitAssociations(o CommitOptions, aliases aliases, seen map[string]bool) ([]CommitAssociation, error) {
	out := []CommitAssociation{}
	events, err := p.Events()
	if err != nil {
		return nil, err
	}
	items, err := p.items()
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.Revision == "" || e.OldRevision != "" || o.Item != "" && e.Item != o.Item ||
			o.Revision == "" && o.Repository != "" && e.Repository != "" && e.Repository != o.Repository {
			continue
		}
		if !revisionPattern.MatchString(e.Revision) || !validLabel(e.Repository) {
			return nil, fmt.Errorf("invalid commit identity in %s", p.log())
		}
		resolved := aliases.resolve(e.Revision)
		if o.Revision != "" && aliases.resolve(o.Revision) != resolved {
			continue
		}
		it, ok := items[e.Item]
		if !ok {
			return nil, fmt.Errorf("commit association names missing item %s in %s", e.Item, p.File())
		}
		key := p.Name + "\x00" + e.Item + "\x00" + e.Repository + "\x00" + e.Revision
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, CommitAssociation{Plan: p.Name, File: it.File, Item: e.Item, Repository: e.Repository, Revision: resolved, OriginalRevision: e.Revision, Subject: e.Commit})
	}
	return out, nil
}

func rewriteHolder(ps []Plan, all []CommitAssociation, a aliases, rewrites map[string]string) (affected bool, holder *Plan) {
	own := map[string]Plan{}
	for _, p := range ps {
		if p.Own {
			own[p.Name] = p
		}
	}
	for _, association := range all {
		for at := association.OriginalRevision; at != ""; at = a[at] {
			if rewrites[at] != "" {
				affected = true
				if p, ok := own[association.Plan]; ok && holder == nil && rewrites[at] != at {
					holder = &p
				}
				break
			}
		}
	}
	return affected, holder
}

func (l *lockedPlan) recordRewrites(part, top, repository string, old []string, rewrites map[string]string, now time.Time) error {
	events, err := l.p.Events()
	if err != nil {
		return err
	}
	kept := map[string]string{}
	for _, e := range events {
		if e.Kind == "commit-rewritten" {
			kept[e.OldRevision] = e.Revision
		}
	}
	item := part
	if item == "" {
		item = l.p.Name
	}
	for _, from := range old {
		if kept[from] == rewrites[from] {
			continue
		}
		if _, err := l.log(Event{Kind: "commit-rewritten", Item: item, Repository: repository, OldRevision: from, Revision: rewrites[from], Worktree: top}, now); err != nil {
			return err
		}
	}
	return nil
}
