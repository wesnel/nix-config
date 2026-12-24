package pinscan

import (
	"os"
	"testing"

	"github.com/wesnel/agent-tools/internal/gitenv"
)

func TestMain(m *testing.M) {
	gitenv.Isolate()
	os.Exit(m.Run())
}

// A change of a workflow or action file pins something where it changes
// the ref an action is run at, and not where it edits other inputs,
// however many lines it touches.
func TestWorkflowPinned(t *testing.T) {
	t.Parallel()
	const head = "jobs:\n  build:\n    steps:\n"
	for _, tc := range []struct {
		name, old, next string
		want            bool
	}{
		{"a tag bumped",
			"      - uses: bullfrogsec/bullfrog@v0.11.1\n", "      - uses: bullfrogsec/bullfrog@v0.11.2\n", true},
		{"a commit pin bumped, its comment too",
			"      - uses: bullfrogsec/bullfrog@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa # v0.11.1\n",
			"      - uses: bullfrogsec/bullfrog@bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb # v0.11.2\n", true},
		{"a commit pin bumped, its comment alone says so",
			"      - uses: bullfrogsec/bullfrog@aaaa\n", "      - uses: bullfrogsec/bullfrog@bbbb # v0.11.2\n", true},
		{"an action added", "", "      - uses: actions/checkout@v4\n", true},
		{"a local action named", "", "      - uses: ./local-action\n", true},
		{"a container named", "", "      - uses: docker://alpine:3.18\n", true},
		{"a quoted key", "", "      - \"uses\": actions/checkout@main\n", true},
		{"a flow mapping", "", "    steps: [{uses: evil/checkout@main}]\n", true},
		{"a local action in flow form", "", "    steps: [{uses: ./local}]\n", true},
		{"a local action with a quoted key", "", "      - \"uses\": ./local\n", true},
		{"a container on a folded scalar's line", "", "        with: >\n          docker://alpine:3.18\n", true},
		{"a folded scalar's ref", "", "          actions/checkout@main\n", true},
		{"a go version bumped", "      - with:\n          go-version: '1.25'\n", "      - with:\n          go-version: '1.26'\n", false},
		{"an environment version bumped", "    env:\n      NODE_VERSION: 20\n", "    env:\n      NODE_VERSION: 22\n", false},
		{"a with input edited",
			"      - uses: bullfrogsec/bullfrog@v0.11.1\n        with:\n          egress-policy: audit\n",
			"      - uses: bullfrogsec/bullfrog@v0.11.1\n        with:\n          egress-policy: block\n", false},
		{"allowed domains edited",
			"        with:\n          allowed-domains: |\n            github.com:443\n",
			"        with:\n          allowed-domains: |\n            github.com:443\n            proxy.golang.org:443\n", false},
		{"a domain that holds the letters uses",
			"        with:\n          allowed-domains: |\n            github.com:443\n",
			"        with:\n          allowed-domains: |\n            github.com:443\n            houses.example.com:443\n", false},
		{"a run step edited", "      - run: make\n", "      - run: make check\n", false},
		{"a word ending in version that is no key", "      - run: echo a\n", "      - run: echo conversion-rate\n", false},
		{"a job renamed, its steps untouched",
			head + "      - uses: a/b@v1\n", "x" + head + "      - uses: a/b@v1\n", false},
		{"an action moved within the file",
			head + "      - uses: a/b@v1\n      - run: x\n", head + "      - run: x\n      - uses: a/b@v1\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := WorkflowPinned(tc.old, tc.next); got != tc.want {
				t.Errorf("WorkflowPinned = %v, want %v", got, tc.want)
			}
		})
	}
}
