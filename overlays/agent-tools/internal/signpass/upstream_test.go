package signpass

import (
	"bufio"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/refusal"
)

func TestDefaultAdvertisement(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, text string
		ok         bool
	}{
		{"default", "ref: refs/heads/main\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/heads/main\n", true},
		{"detached", a + "\tHEAD\n" + a + "\trefs/heads/main\n", false},
		{"topic only", "ref: refs/heads/main\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/heads/topic\n", false},
		{"moved", "ref: refs/heads/main\tHEAD\n" + a + "\tHEAD\n" + b + "\trefs/heads/main\n", false},
		{"duplicate", "ref: refs/heads/main\tHEAD\n" + a + "\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/heads/main\n", false},
		{"tag", "ref: refs/tags/v1\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/tags/v1\n", false},
		{"malformed", "not an advertisement", false},
		{"empty branch", "ref: refs/heads/\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/heads/\n", false},
		{"invalid branch", "ref: refs/heads/a..b\tHEAD\n" + a + "\tHEAD\n" + a + "\trefs/heads/a..b\n", false},
		{"invalid oid", "ref: refs/heads/main\tHEAD\nxxx\tHEAD\nxxx\trefs/heads/main\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := defaultAdvertisement(tc.text)
			if tc.ok {
				if err != nil || got != a {
					t.Fatalf("got %q, %v", got, err)
				}
			} else if err == nil {
				t.Fatal("invalid advertisement accepted")
			}
		})
	}
}

// readUpstreamCommit takes a commit from cat-file --batch only when the
// object it reads hashes to the ID asked for, and gives its parents.
func TestReadUpstreamCommit(t *testing.T) {
	t.Parallel()
	const base = "0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e"
	// batch is cat-file --batch's answer for oid holding raw.
	batch := func(oid, raw string) *bufio.Reader {
		return bufio.NewReader(strings.NewReader(fmt.Sprintf("%s commit %d\n%s\n", oid, len(raw), raw)))
	}
	oid, raw := commitObject("sha1", base, "", "Add a")
	root, rootRaw := commitObject("sha1", "", "", "Start")
	long, longRaw := commitObject("sha256", strings.Repeat("c", 64), "", "Add a")
	for _, c := range []struct {
		name     string
		reader   *bufio.Reader
		oid      string
		parents  []string
		refusing string
	}{
		{"a commit", batch(oid, raw), oid, []string{base}, ""},
		{"a root", batch(root, rootRaw), root, nil, ""},
		{"SHA-256", batch(long, longRaw), long, []string{strings.Repeat("c", 64)}, ""},
		{"another object under the ID", batch(oid, rootRaw), oid, nil, "hash mismatch for upstream commit " + oid[:12]},
		{"missing", bufio.NewReader(strings.NewReader(oid + " missing\n")), oid, nil, "upstream commit " + oid[:12] + " is unavailable"},
		{"a tree", bufio.NewReader(strings.NewReader(fmt.Sprintf("%s tree %d\n%s\n", oid, len(raw), raw))), oid, nil, "is unavailable"},
		{"unframed", bufio.NewReader(strings.NewReader(fmt.Sprintf("%s commit %d\n%sX", oid, len(raw), raw))), oid, nil,
			"invalid upstream commit framing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			parents, err := readUpstreamCommit(c.reader, c.oid, len(c.oid))
			if c.refusing != "" {
				var r refusal.Refusal
				if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refusing) {
					t.Errorf("readUpstreamCommit: %v, %v; want a refusal saying %q", parents, err, c.refusing)
				}
				return
			}
			if err != nil || !slices.Equal(parents, c.parents) {
				t.Errorf("readUpstreamCommit = %v, %v; want %v", parents, err, c.parents)
			}
		})
	}
	t.Run("a parent of the other format", func(t *testing.T) {
		t.Parallel()
		_, err := upstreamParents([]byte("tree "+base+"\nparent "+strings.Repeat("c", 64)+"\n\nAdd a\n"), 40)
		if err == nil || !strings.Contains(err.Error(), "invalid upstream parent") {
			t.Errorf("upstreamParents: %v; want the parent refused", err)
		}
	})
}

// A resumed push to a mirror goes only where its lease named: a url.*
// insteadOf or pushInsteadOf rewrite of that URL stops it.
func TestUnchangedMirrorURL(t *testing.T) {
	t.Parallel()
	const destination = "git@github.com:wesnel/repo.git"
	regexp := []string{"--no-pager", "config", "--null", "--get-regexp", `^url\..*\.(insteadof|pushinsteadof)$`}
	for _, c := range []struct {
		name    string
		listed  string
		code    int
		refused string
	}{
		{"no rewrites", "", 1, ""},
		{"a rewrite of another URL", "url.git@gitlab.com:.insteadof\nhttps://gitlab.com/\x00", 0, ""},
		{"an insteadOf", "url.git@evil.example:.insteadof\ngit@github.com:\x00", 0, "is rewritten by Git configuration"},
		{"a pushInsteadOf", "url.ssh://other/.pushinsteadof\ngit@github.com:wesnel/\x00", 0, "is rewritten by Git configuration"},
		{"a rewrite to itself", "url.git@github.com:.insteadof\ngit@github.com:\x00", 0, ""},
		{"an entry without a value", "url.x.insteadof\x00", 0, "cannot inspect mirror URL rewrites"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			reply := says(c.listed, regexp...)
			reply.Code = c.code
			err := unchangedMirrorURL(faked(t, reply), destination)
			if c.refused == "" {
				if err != nil {
					t.Errorf("unchangedMirrorURL: %v", err)
				}
				return
			}
			var r refusal.Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("unchangedMirrorURL: %v; want a refusal saying %q", err, c.refused)
			}
		})
	}
}
