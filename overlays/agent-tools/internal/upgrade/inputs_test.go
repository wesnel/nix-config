package upgrade

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func flakeNode(owner, rev, extra string) string {
	return `{"locked": {"type": "github", "owner": "` + owner + `", "repo": "nixpkgs", "rev": "` + rev + `", "narHash": "sha256-` +
		rev[:4] + `="` + extra + `}, "original": {"type": "github", "owner": "` + owner + `", "repo": "nixpkgs"}}`
}

func keys(pins []Pin) string {
	var k []string
	for _, p := range pins {
		k = append(k, p.Key)
	}
	return strings.Join(k, " ")
}

// What an input resolves to is a pin, whichever node holds it: an input
// pointed at another node moves though no node does.
func TestFlakeInputEdges(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	swap := func(rootTo, hmTo string) []byte {
		return []byte(`{"nodes": {"nixpkgs": ` + flakeNode("nixos", a, "") + `, "nixpkgs_2": ` + flakeNode("nixos", b, "") +
			`, "hm": {"inputs": {"nixpkgs": "` + hmTo + `"}, "locked": {"type": "github", "owner": "nix-community", ` +
			`"repo": "home-manager", "rev": "` + a + `", "narHash": "sha256-h="}}, "root": {"inputs": {"nixpkgs": "` + rootTo +
			`", "hm": "hm"}}}, "root": "root", "version": 7}`)
	}
	pins := flakePins("flake.lock", swap("nixpkgs", "nixpkgs_2"), swap("nixpkgs_2", "nixpkgs"))
	if keys(pins) != "flake.lock#input hm/nixpkgs flake.lock#input nixpkgs" {
		t.Fatalf("swapped inputs: %s", keys(pins))
	}
	for _, p := range pins {
		if !p.Moved() || p.Owner != "nixos" {
			t.Errorf("%+v", p)
		}
	}
	if p := pins[1]; p.OldRef != a || p.NewRef != b {
		t.Errorf("root's nixpkgs %+v", p)
	}

	// An input pointed at a new node is that node moved, not only added.
	repoint := func(withNew bool, rootTo string) []byte {
		s := `{"nodes": {"nixpkgs": ` + flakeNode("nixos", a, "")
		if withNew {
			s += `, "nixpkgs_9": ` + flakeNode("nixos", b, "")
		}
		return []byte(s + `, "root": {"inputs": {"nixpkgs": "` + rootTo + `"}}}, "root": "root", "version": 7}`)
	}
	pins = flakePins("flake.lock", repoint(false, "nixpkgs"), repoint(true, "nixpkgs_9"))
	if !strings.Contains(keys(pins), "flake.lock#input nixpkgs") {
		t.Errorf("repointed: %s", keys(pins))
	}
	for _, p := range pins {
		if p.Key == "flake.lock#input nixpkgs" && (!p.Moved() || p.OldRef != a || p.NewRef != b) {
			t.Errorf("%+v", p)
		}
	}

	// An input following another resolves to that one's node.
	follows := func(to string) []byte {
		return []byte(`{"nodes": {"nixpkgs": ` + flakeNode("nixos", a, "") + `, "nixpkgs_2": ` + flakeNode("nixos", b, "") +
			`, "hm": {"inputs": {"nixpkgs": ["nixpkgs"]}, "locked": {"type": "github", "owner": "nix-community", ` +
			`"repo": "home-manager", "rev": "` + a + `", "narHash": "sha256-h="}}, "root": {"inputs": {"nixpkgs": "` + to +
			`", "hm": "hm"}}}, "root": "root", "version": 7}`)
	}
	if got := keys(flakePins("flake.lock", follows("nixpkgs"), follows("nixpkgs_2"))); got != "flake.lock#input hm/nixpkgs flake.lock#input nixpkgs" {
		t.Errorf("followed: %s", got)
	}

	// A node's dir is part of what it locks.
	dirs := func(dir string) []byte {
		return []byte(`{"nodes": {"nixpkgs": ` + flakeNode("nixos", a, `, "dir": "`+dir+`"`) +
			`, "root": {"inputs": {"nixpkgs": "nixpkgs"}}}, "root": "root", "version": 7}`)
	}
	if pins := flakePins("flake.lock", dirs("lib"), dirs("pkgs")); len(pins) != 1 || !pins[0].Moved() {
		t.Errorf("dir moved: %+v", pins)
	}
}

// A clone command that outlasts the options' timeout is reported as
// stopped, and the configuration the environment passes git never
// reaches one, which the world's git checks.
func TestCloneCommands(t *testing.T) {
	t.Parallel()
	w := setWorld(t)
	old, next := w.clone(t, "acme", "lib")
	p := Pin{Owner: "acme", Repo: "lib", OldRef: old, NewRef: next}
	w.env = w.env.Set("GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.abbrev", "GIT_CONFIG_VALUE_0=40",
		"GIT_CONFIG_PARAMETERS='core.abbrev'='40'")
	text, err := cloneLog(w.ctx(t), w.o, p)
	if err != nil || text.Body != "a77043f Drop the old flag\na4e7dd6 Add the widget" {
		t.Errorf("with the environment's config: %q, %v", text.Body, err)
	}

	// A clone command past the options' timeout is stopped. A Fake's
	// answer cannot be interrupted, so the timeout has passed before the
	// command starts (0 is production's), and the clone answers none.
	w.clones[w.o.Clones+"/acme/lib"].bounded = true
	o := w.o
	o.testCloneTimeout = -time.Nanosecond
	if _, err := cloneLog(w.ctx(t), o, p); err == nil || !strings.Contains(err.Error(), "stopped after -1ns") {
		t.Errorf("a clone command past its timeout: %v; want it stopped after the options' -1ns", err)
	}
}

// A refused cache says why, naming the directory and the mode it needs.
func TestCacheRefusedSays(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "upgrade")
	os.Mkdir(dir, 0o755)
	os.Chmod(dir, 0o755)
	if err := CacheProblem(Options{Cache: dir}); err == nil || !strings.Contains(err.Error(), dir) ||
		!strings.Contains(err.Error(), "0700") {
		t.Errorf("CacheProblem: %v", err)
	}
}
