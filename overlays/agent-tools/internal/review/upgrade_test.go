package review

import (
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/upgrade"
)

// Upstream text and the change's names reach the prompt with nothing a
// reader could take for the end of a line but a newline, and names with
// no line break or backtick at all.
func TestUpstreamSeparators(t *testing.T) {
	t.Parallel()
	if got := plain("a`b c d\u0085e\nf\x1bg"); got != "a?b?c?d?e?f?g" {
		t.Errorf("plain: %q", got)
	}
	if got := upstream("a b c\u0085d\ne\tf\x1bg"); got != "a b c d\ne\tf g" {
		t.Errorf("upstream: %q", got)
	}
}

// A pin only the diff explains is settled by the reply's reading of it,
// and a pin standing for others is read by any of their keys, which the
// prompt lists.
func TestUpgradeReadKeys(t *testing.T) {
	t.Parallel()
	diffOnly := upgrade.Pin{Key: "flake.nix", File: "flake.nix", Kind: "flake-nix", Old: "a", New: "b"}
	merged := upgrade.Pin{Key: "flake.lock#input hm/nixpkgs", Covers: []string{"flake.lock#input nixpkgs"}, File: "flake.lock",
		Kind: "flake", Owner: "nixos", Repo: "nixpkgs", Old: "a", New: "b"}
	u := &upgrades{pins: []upgrade.Pin{diffOnly, merged}, gathered: []upgrade.Gathered{
		{Pin: diffOnly, Why: "read the diff"},
		{Pin: merged, Texts: []upgrade.Text{{Source: "log", Body: "x"}}},
	}}
	if s := u.section(); !strings.Contains(s, "`flake.lock#input nixpkgs`") {
		t.Errorf("section names no covered key:\n%s", s)
	}
	out := &Output{Upgrades: []UpgradeRead{{Pin: "flake.nix", Old: "a", New: "b", Read: true},
		{Pin: "flake.lock#input nixpkgs", Old: "a", New: "b", Read: true}}}
	u.add(&span{}, out)
	if len(out.Findings) != 0 {
		t.Errorf("findings %+v", out.Findings)
	}
	out = &Output{}
	u.add(&span{}, out)
	if len(out.Findings) != 2 {
		t.Errorf("unread: %+v", out.Findings)
	}
}
