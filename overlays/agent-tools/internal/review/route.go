package review

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/wesnel/agent-tools/internal/routes"
)

// routeChange routes the change r to the focused reviews it needs: by the
// content scan of every commit from where the change starts, by the
// built-in rules and the operator's, and by the routes a general review's
// reply named, where out is one. Each source only adds.
func routeChange(ctx context.Context, r *span, out *Output, log io.Writer) []routes.Route {
	rules := slices.Clone(routes.Builtin)
	settings, err := r.settings()
	if err != nil {
		fmt.Fprintf(log, "%s: the operator's route rules are left out: %v\n", name, err)
	} else {
		rules = append(rules, settings.Routes...)
	}
	base := routes.MergeBase(ctx, r.top, r.tip)
	if base == "" {
		fmt.Fprintf(log, "%s: this repository has no default branch to measure the change from, so only %s is scanned for "+
			"the reviews it needs; fetch origin's default branch to route the whole of it\n", name, r.given)
		base = r.base
	}
	found := map[string]*routes.Route{}
	scanned, err := routes.Scan(ctx, r.top, base, r.tip, rules)
	if err != nil {
		fmt.Fprintf(log, "%s: the change's commits could not be scanned for the reviews they need: %v\n", name, err)
	}
	for _, rt := range scanned {
		for _, why := range rt.Why {
			addRoute(found, rt.Route, why, rt.Commits)
		}
	}
	if out != nil {
		reviewed, _ := r.git().Run("-C", r.top, "rev-list", "--reverse", "--no-merges", r.base+".."+r.tip)
		for _, p := range out.proposed {
			if !routes.IsKnown(p.Route) {
				fmt.Fprintf(log, "%s: the reviewer named the route %q, which no focused review exists for; it is left out\n", name, p.Route)
				continue
			}
			addRoute(found, p.Route, "the reviewer: "+strings.TrimSpace(p.Why), touching(r, reviewed, p.Paths))
		}
	}
	all, _ := r.git().Run("-C", r.top, "rev-list", "--reverse", "--no-merges", base+".."+r.tip)
	order := strings.Fields(all)
	var list []routes.Route
	for _, route := range slices.Sorted(maps.Keys(found)) {
		rt := found[route]
		slices.SortStableFunc(rt.Commits, func(a, b string) int { return slices.Index(order, a) - slices.Index(order, b) })
		list = append(list, *rt)
	}
	return list
}

func addRoute(found map[string]*routes.Route, route, why string, commits []string) {
	rt := found[route]
	if rt == nil {
		rt = &routes.Route{Route: route}
		found[route] = rt
	}
	if !slices.Contains(rt.Why, why) {
		rt.Why = append(rt.Why, why)
	}
	for _, c := range commits {
		if !slices.Contains(rt.Commits, c) {
			rt.Commits = append(rt.Commits, c)
		}
	}
}

// touching are the commits of reviewed that change one of paths, or a
// file below one; all of reviewed where none does, since the reviewer saw
// only the range it was given.
func touching(r *span, reviewed string, paths []string) []string {
	var hits []string
	for _, c := range strings.Fields(reviewed) {
		names, err := r.git().Run("-C", r.top, "diff-tree", "-r", "--name-only", "--no-commit-id", "--no-renames", "--root", c)
		if err != nil {
			continue
		}
		for _, f := range strings.Split(names, "\n") {
			if slices.ContainsFunc(paths, func(p string) bool {
				p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
				return p != "" && (f == p || strings.HasPrefix(f, p+"/"))
			}) {
				hits = append(hits, c)
				break
			}
		}
	}
	if len(hits) == 0 {
		return strings.Fields(reviewed)
	}
	return hits
}
