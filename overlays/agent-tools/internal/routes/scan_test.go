package routes

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
	"github.com/wesnel/agent-tools/internal/pinscan"
	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

func routed(t *testing.T, got []Route) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, r := range got {
		out[r.Route] = r.Commits
	}
	return out
}

// The scan routes each commit by its changed paths and its added and
// removed lines, from where the change starts, and operator rules only add.
// The repository's origin/main holds a server listening on a port, and its
// branch work holds a commit above it for each case.
func TestScan(t *testing.T) {
	t.Parallel()
	ctx, c := scanned(t)
	base := MergeBase(ctx, "/repo", "work")
	if base != c["Add the server"] {
		t.Fatalf("merge base %s", base)
	}
	got, err := Scan(ctx, "/repo", base, "work", Builtin)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{c["Run a helper"], c["Add a dependency"], c["Stop listening"], c["Allow a tool"]}
	if r := routed(t, got); strings.Join(r["security"], " ") != strings.Join(want, " ") ||
		strings.Join(r["compat"], " ") != c["Take a flag"] || strings.Join(r["upgrade"], " ") != c["Add a dependency"] ||
		len(r) != 3 {
		t.Errorf("routes %+v, want security for %v, compat for %s and upgrade for %s",
			got, want, c["Take a flag"], c["Add a dependency"])
	}
	for _, r := range got {
		if len(r.Why) == 0 {
			t.Errorf("no reason given: %+v", r)
		}
	}

	extra := append(Builtin, Rule{Route: "security", Paths: []string{"docs/secret/**"}, Why: "secrets docs"})
	got, err = Scan(ctx, "/repo", base, "work", extra)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, c["Document secrets"])
	if r := routed(t, got); strings.Join(r["security"], " ") != strings.Join(want, " ") {
		t.Errorf("with an operator rule: %+v, want %v", got, want)
	}
}

// A path git quotes in a patch's headers, for a space, a quote or a
// control character in it, is matched by its lines as any other is.
func TestScanQuotedPaths(t *testing.T) {
	t.Parallel()
	ctx, c := scanned(t)
	var want []string
	for _, name := range []string{"a b/run.go", "q\"uote.go", "tab\there.go", "ünï.go"} {
		want = append(want, c["Run from "+name])
	}
	// "Link it" makes ünï.go a symlink: a change of type has two sections
	// in the patch, for one path.
	want = append(want, c["Link it"])
	got, err := Scan(ctx, "/repo", c["Start"], "HEAD", Builtin)
	if err != nil {
		t.Fatal(err)
	}
	if r := routed(t, got); strings.Join(r["security"], " ") != strings.Join(want, " ") {
		t.Errorf("routes %+v, want security for %v", got, want)
	}
}

func TestRuleCheck(t *testing.T) {
	for name, r := range map[string]Rule{
		"unknown route": {Route: "style", Paths: []string{"x"}, Why: "x"},
		"nothing":       {Route: "security", Why: "x"},
		"bad line":      {Route: "security", Lines: []string{"("}, Why: "x"},
		"no reason":     {Route: "security", Paths: []string{"x"}},
		"bad glob":      {Route: "security", Paths: []string{"[x"}, Why: "x"},
		"removed paths": {Route: "security", Paths: []string{"x"}, Removed: true, Why: "x"},
	} {
		var refused refusal.Refusal
		if err := r.Check(); !errors.As(err, &refused) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	for _, r := range Builtin {
		if err := r.Check(); err != nil {
			t.Errorf("built-in %+v: %v", r, err)
		}
	}
}

// The built-in compat rules route a commit that adds or removes a line
// defining what outlives it, and not one that only resembles it.
func TestCompatRules(t *testing.T) {
	rules, err := compile(Builtin)
	if err != nil {
		t.Fatal(err)
	}
	const plans = "overlays/agent-tools/internal/plans/log.go"
	for _, tc := range []struct {
		path, line string
		want       bool
	}{
		// Go flags.
		{"cmd/x/main.go", `	verbose := flags.Bool("verbose", false, "")`, true},
		{"cmd/x/main.go", `	timeout := flags.Duration("timeout", time.Minute, "")`, true},
		{"cmd/x/main.go", `	flag.StringVar(&name, "name", "", "the name")`, true},
		{"cmd/x/main.go", `	n := flag.Int("n", 1, "")`, true},
		{"cmd/x/main.go", `	fs.Var(&list, "path", "")`, true},
		{"cmd/x/main.go", `	cmdFlags.TextVar(&level, "level", slog.LevelInfo, "")`, true},
		{"cmd/x/main.go", `	flags.Parse(args)`, false},
		{"cmd/x/main.go", `	flag.Parse()`, false},
		{"cmd/x/main.go", `	slog.String("key", value)`, false},
		{"cmd/x/main.go", `	return b.String()`, false},
		{"cmd/x/main.go", `	flagName.String("x")`, false},
		{"README.md", `flags.Bool("verbose", false, "")`, false},
		// JSON tags.
		{"internal/x/x.go", "	Name string `json:\"name,omitempty\"`", true},
		{"internal/x/x.go", "	Name string `yaml:\"name\" json:\"-\"`", true},
		{"internal/x/x.go", "	Name string `jsonschema:\"required\"`", false},
		{"internal/x/x.go", "	Name string `yaml:\"name\"`", false},
		{"internal/x/x.go", `	data, err := json.Marshal(v)`, false},
		{"docs/x.md", "Name string `json:\"name\"`", false},
		// Nix options.
		{"modules/x/default.nix", `    enable = mkEnableOption "x";`, true},
		{"modules/x/default.nix", `    port = lib.mkOption {`, true},
		{"modules/x/default.nix", `    package = mkPackageOption pkgs "x" {};`, true},
		{"modules/x/default.nix", `  imports = [(mkRenamedOptionModule ["a"] ["b"])];`, true},
		{"modules/x/default.nix", `    port = lib.mkOptionDefault 80;`, false},
		{"modules/x/default.nix", `    config = mkIf cfg.enable {`, false},
		{"docs/options.md", "Each `mkOption` takes a type.", false},
		// Emacs customisations.
		{"lisp/x.el", `(defcustom x-width 80`, true},
		{"lisp/x.el", `  (defcustom x-width 80`, true},
		{"lisp/x.el", `(define-obsolete-variable-alias 'x-old 'x-new "1.2")`, true},
		{"lisp/x.el", `(defvar x-width 80)`, false},
		{"lisp/x.el", `(defcustom-x x-width)`, false},
		{"lisp/x.el", `(setopt x-width 80)`, false},
		{"README.md", `(defcustom x-width 80`, false},
		// Agent-tools' plan files.
		{plans, `	Kinds = []string{"planned", "plan-reviewed"}`, true},
		{plans, `		"reviewed", "finding-settled", "asked"}`, true},
		{plans, `	routedKind = "routed"`, true},
		{plans, `		block := []string{"*** " + title, ":PROPERTIES:", ":FOUND_IN: " + o.FoundIn, ":END:"}`, true},
		{plans, `var trackedProperties = []string{"WORKTREES", "BRANCHES"}`, true},
		{plans, `	return refusal.New("%s is not a plan", name)`, false},
		{plans, `	kind := e.Kind`, false},
		{plans, `	if e.Kind == receiptKind {`, false},
		{plans, `	return slices.Contains(trackedProperties, name)`, false},
		{plans, `	for _, e := range events {`, false},
		{"internal/guard/x.go", `		block := []string{":PROPERTIES:", ":ID: " + id, ":END:"}`, false},
		{"internal/guard/x.go", `	routedKind = "routed"`, false},
	} {
		// A JSON tag routes only where a line holding it is removed,
		// which a rename also does; every other rule either way.
		onlyRemoved := strings.Contains(tc.line, "json:\"")
		for _, sign := range []string{"-", "+"} {
			want := tc.want && (sign == "-" || !onlyRemoved)
			got := false
			for _, r := range rules {
				if r.Route == "compat" && matches(map[string][]string{tc.path: {sign + tc.line}}, r) {
					got = true
				}
			}
			if got != want {
				t.Errorf("%s: %s%s: routed to compat %v, want %v", tc.path, sign, tc.line, got, want)
			}
		}
	}
}

// The built-in upgrade rules route a commit that changes a lock file, a
// version pin in a Nix file, and not one that only resembles one (a
// workflow's change is TestUpgradeWorkflowRule's); security keeps every
// lock file too.
func TestUpgradeRules(t *testing.T) {
	rules, err := compile(Builtin)
	if err != nil {
		t.Fatal(err)
	}
	routesOf := func(path, line string) map[string]bool {
		got := map[string]bool{}
		for _, r := range rules {
			if matches(map[string][]string{path: {line}}, r) {
				got[r.Route] = true
			}
		}
		return got
	}
	for _, tc := range []struct {
		path, line string
		want       bool
	}{
		{"flake.lock", `        "rev": "abc",`, true},
		{"sub/go.mod", `	golang.org/x/mod v0.21.0`, true},
		{"go.sum", `golang.org/x/mod v0.21.0 h1:x=`, true},
		{"web/package-lock.json", `"version": "1.2.3",`, true},
		{"Cargo.lock", `version = "1.0.0"`, true},
		{"overlays/x/default.nix", `  version = "1.2.3";`, true},
		{"overlays/x/default.nix", `    rev = "v${version}";`, true},
		{"overlays/x/default.nix", `    hash = "sha256-AAAA";`, true},
		{"overlays/x/default.nix", `  vendorHash = null;`, true},
		{"overlays/x/default.nix", `  npmDepsHash = "sha256-B";`, true},
		{"overlays/x/default.nix", `  finalImageTag = "1.2";`, true},
		{"overlays/x/default.nix", `    imageDigest = "sha256:abc";`, true},
		{"overlays/x/default.nix", `    tag = "v1";`, true},
		// A line's pattern cannot tell a string from code: routing too
		// often costs a review, and missing a pin on one line costs more.
		{"overlays/x/default.nix", `  description = "the version = 2 of it";`, true},
		{"overlays/x/default.nix", `  description = "the version 2 of it";`, false},
		{"overlays/x/default.nix", `  versionCheck = true;`, false},
		{"overlays/x/default.nix", `  inherit version;`, false},
		{"README.md", `  version = "1.2.3";`, false},
		// A workflow's lines decide nothing alone: TestUpgradeWorkflowRule
		// and pinscan's TestWorkflowPinned read its change whole.
		{".github/workflows/ci.yml", `      - run: make`, false},
		{"docs/ci.md", `      - uses: actions/checkout@v4`, false},
		{"modules/x.nix", `    url = "https://example.com";`, false},
		{"pkgs/x.nix", `  src = fetchFromGitHub { owner = "o"; repo = "r"; rev = "v2.0"; hash = "sha256-B="; };`, true},
		{"pkgs/y.nix", `    sha512 = "BBB";`, true},
		{"pkgs/y.nix", `    outputHash = "sha256-B=";`, true},
		{"pkgs/y.nix", `    myversion = "1";`, false},
		{"nix/sources.json", `    "rev": "abc",`, true},
		{"npins/sources.json", `    "revision": "abc",`, true},
		{"go.work", `go 1.26`, true},
		{"go.work.sum", `example.com/m v1.0.0 h1:CCCC=`, true},
	} {
		for _, sign := range []string{"-", "+"} {
			if got := routesOf(tc.path, sign+tc.line)["upgrade"]; got != tc.want {
				t.Errorf("%s: %s%s: routed to upgrade %v, want %v", tc.path, sign, tc.line, got, tc.want)
			}
		}
	}
	for _, f := range LockFiles {
		name := "x/" + strings.TrimPrefix(f, "**/")
		if got := routesOf(name, "+x"); !got["security"] || !got["upgrade"] {
			t.Errorf("%s routes to %v, want security and upgrade", name, got)
		}
	}
}

// A workflow or action file is routed to upgrade by what its change pins,
// from its text before and after, not by the lines it touches: an action's
// ref moving routes, whether by tag or by commit with a comment; an edit
// of a step's inputs does not.
func TestUpgradeWorkflowRule(t *testing.T) {
	t.Parallel()
	rules, err := compile(Builtin)
	if err != nil {
		t.Fatal(err)
	}
	upgrade := func(path, old, next string) bool {
		for _, r := range rules {
			if r.Route != "upgrade" || !slices.ContainsFunc(r.paths, func(re *regexp.Regexp) bool { return re.MatchString(path) }) {
				continue
			}
			if r.Changed != nil && r.Changed(old, next) {
				return true
			}
			if matches(map[string][]string{path: lineChanges(old, next)}, r) {
				return true
			}
		}
		return false
	}
	const bullfrog = "      - uses: bullfrogsec/bullfrog@%s\n        with:\n          allowed-domains: |\n            github.com:443\n%s"
	at := func(ref, more string) string { return fmt.Sprintf(bullfrog, ref, more) }
	for _, tc := range []struct {
		name, path, old, next string
		want                  bool
	}{
		{"bullfrog bumped", ".github/workflows/ci.yml", at("v0.11.1", ""), at("v0.11.2", ""), true},
		{"bullfrog pinned to a commit with a comment", ".github/workflows/ci.yml",
			at("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa # v0.11.1", ""),
			at("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb # v0.11.2", ""), true},
		{"a composite action's action bumped", "x/action.yml", at("v1", ""), at("v2", ""), true},
		{"a go version input bumped, which upgrade has no reader for", ".github/workflows/ci.yml", "          go-version: '1.25'\n", "          go-version: '1.26'\n", false},
		{"allowed-domains edited", ".github/workflows/ci.yml", at("v0.11.1", ""), at("v0.11.1", "            proxy.golang.org:443\n"), false},
		{"with inputs edited", ".github/workflows/ci.yml",
			at("v0.11.1", "          egress-policy: audit\n"), at("v0.11.1", "          egress-policy: block\n"), false},
		{"a domain holding the letters uses", ".github/workflows/ci.yml",
			at("v0.11.1", ""), at("v0.11.1", "            houses.example.com:443\n"), false},
		{"a file that is no workflow", "docs/ci.md", at("v1", ""), at("v2", ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := upgrade(tc.path, tc.old, tc.next); got != tc.want {
				t.Errorf("routed to upgrade %v, want %v", got, tc.want)
			}
		})
	}
}

// lineChanges are the lines old and next do not share, marked - and +, as
// a scan's diff gives them.
func lineChanges(old, next string) []string {
	removed, added := pinscan.ChangedLines(old, next)
	var out []string
	for _, l := range removed {
		out = append(out, "-"+l.Text)
	}
	for _, l := range added {
		out = append(out, "+"+l.Text)
	}
	return out
}

// A Nix change is routed to upgrade as its scanner reads the file whole:
// a line naming what may pin in code is, prose in a string is not.
// Each case's commit "tip" changes x.nix from commit "base": a url, a
// getFlake reference, prose in an indented string, a stateVersion.
func TestScanNixFiles(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"url": true, "getFlake": true, "prose": false, "stateVersion": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, c := scanned(t)
			rs, err := Scan(ctx, "/repo", c["base"], c["tip"], Builtin)
			got := slices.ContainsFunc(rs, func(r Route) bool { return r.Route == "upgrade" })
			if err != nil || got != want {
				t.Errorf("routes %+v (%v), want upgrade %v", rs, err, want)
			}
		})
	}
}

// A flake.nix edit is the upgrade review's where flake.lock's pins move,
// where it changes a line the Nix scanner reads as pinning, or where the
// flake has a nixConfig, which may change the caches and keys Nix trusts;
// not where it only sets options in the flake's outputs. CI refuses a
// flake.lock that flake.nix has outgrown, so an input moves only with it.
// Each case's commit "tip" changes flake.nix or flake.lock from "base".
func TestScanFlake(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"an option, no pin moved":                        false,
		"a pin bumped":                                   true,
		"a key trusted in nixConfig":                     true,
		"an input moved, flake.lock stale":               true,
		"an input moved behind a comment of the old one": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, c := scanned(t)
			rs, err := Scan(ctx, "/repo", c["base"], c["tip"], Builtin)
			got := slices.ContainsFunc(rs, func(r Route) bool { return r.Route == "upgrade" })
			if err != nil || got != want {
				t.Errorf("routes %+v (%v), want upgrade %v", rs, err, want)
			}
		})
	}
}

// A commit that adds a JSON field is not routed to compat; one that
// renames or removes a field's tag is.
func TestScanJSONTags(t *testing.T) {
	t.Parallel()
	ctx, c := scanned(t)
	got, err := Scan(ctx, "/repo", c["Start"], "HEAD", Builtin)
	if err != nil {
		t.Fatal(err)
	}
	renamed, removed := c["Rename a field"], c["Drop a field"]
	if r := routed(t, got); strings.Join(r["compat"], " ") != renamed+" "+removed || len(r) != 1 {
		t.Errorf("routes %+v, want compat for %s %s", got, renamed, removed)
	}
}

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		glob, path string
		want       bool
	}{
		{"**/go.mod", "go.mod", true},
		{"**/go.mod", "a/b/go.mod", true},
		{"**/go.mod", "a/go.mod.x", false},
		{".github/workflows/**", ".github/workflows/ci.yml", true},
		{".github/workflows/**", ".github/x.yml", false},
		{"**/*.go", "a/b.go", true},
		{"**/*.go", "a/b.gox", false},
		{"*.md", "a/b.md", false},
		{"**/.claude/**", "x/.claude/settings.json", true},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
	} {
		if got := Match(tc.glob, tc.path); got != tc.want {
			t.Errorf("Match(%q, %q) = %v", tc.glob, tc.path, got)
		}
	}
}

// A changed file that holds tests beside its code, which red-check cannot
// tell apart, is named for the reviewer; a Go file never is. "Add code with
// its tests" adds Rust and Python files with and without tests beside their
// code, and a Go test file.
func TestSharedFiles(t *testing.T) {
	t.Parallel()
	ctx, c := scanned(t)
	got, err := SharedFiles(ctx, "/repo", c["Take a flag"], "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "src/lib.rs x.py" {
		t.Errorf("shared files %v", got)
	}
}
