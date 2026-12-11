package review

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
)

// instructionGit answers the commands instructionDocs runs in /repo for
// the change startID..grownID: BASE's tree holds base's files, and TIP
// writes tip's over them.
func instructionGit(t *testing.T, base, tip map[string]string) git.Answer {
	t.Helper()
	nul := func(paths []string) []byte {
		var b bytes.Buffer
		for _, p := range paths {
			b.WriteString(p + "\x00")
		}
		return b.Bytes()
	}
	var changed []string
	for p, body := range tip {
		if old, ok := base[p]; !ok || old != body {
			changed = append(changed, p)
		}
	}
	slices.Sort(changed)
	return func(_ string, _ []string, _ []byte, args []string) ([]byte, string, int) {
		line := strings.Join(args, " ")
		switch line {
		case "-C /repo ls-tree -r -z --name-only " + startID:
			return nul(slices.Sorted(maps.Keys(base))), "", 0
		case "-C /repo diff -z --name-only --no-renames " + startID + " " + grownID:
			return nul(changed), "", 0
		}
		if p, ok := strings.CutPrefix(line, "-C /repo cat-file blob "+startID+":"); ok {
			if body, ok := base[p]; ok {
				return []byte(body), "", 0
			}
			return nil, "fatal: path '" + p + "' does not exist in '" + startID + "'\n", 128
		}
		t.Errorf("git %q has no answer", args)
		return nil, "fatal: no answer\n", 128
	}
}

// listedDocs is docs as "path (why)" lines, for comparing with a literal list.
func listedDocs(docs []instructionDoc) []string {
	var out []string
	for _, d := range docs {
		out = append(out, d.path+" ("+d.why+")")
	}
	return out
}

func TestInstructionDocs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		base, tip map[string]string
		want      []string
		more      int
	}{
		{
			name: "agent docs at the root and above a changed path, not beside an unchanged one",
			base: map[string]string{
				"AGENTS.md": "a", "a/AGENTS.md": "a", "a/b/CLAUDE.md": "a", "a/b/x.go": "x",
				"c/AGENTS.md": "a", "c/y.go": "y",
			},
			tip: map[string]string{"a/b/x.go": "x2"},
			want: []string{
				"AGENTS.md (convention)", "a/AGENTS.md (convention)", "a/b/CLAUDE.md (convention)",
			},
		},
		{
			name: "other tools' instruction files",
			base: map[string]string{
				"GEMINI.md": "g", "CONTRIBUTING.md": "c", ".github/CONTRIBUTING.md": "c", "docs/CONTRIBUTING.md": "c",
				".github/copilot-instructions.md": "c", ".cursorrules": "c", ".cursor/rules/style.mdc": "c",
				"x.go": "x",
			},
			tip: map[string]string{"x.go": "x2"},
			want: []string{
				"GEMINI.md (convention)", "CONTRIBUTING.md (convention)", ".github/CONTRIBUTING.md (convention)",
				"docs/CONTRIBUTING.md (convention)", ".github/copilot-instructions.md (convention)",
				".cursorrules (convention)", ".cursor/rules/style.mdc (convention)",
			},
		},
		{
			name: "path-scoped instructions only where applyTo matches a changed path",
			base: map[string]string{
				".github/instructions/go.instructions.md":   "---\napplyTo: \"docs/**,**/*.go\"\n---\nGo rules\n",
				".github/instructions/docs.instructions.md": "---\napplyTo: \"docs/**\"\n---\nDoc rules\n",
				".github/instructions/all.instructions.md":  "Rules for everything\n",
				"cmd/x.go": "x",
			},
			tip: map[string]string{"cmd/x.go": "x2"},
			want: []string{
				".github/instructions/all.instructions.md (convention)",
				".github/instructions/go.instructions.md (applyTo **/*.go matches cmd/x.go)",
			},
		},
		{
			name: "path-scoped front matter with CRLF line endings",
			base: map[string]string{
				".github/instructions/docs.instructions.md": "---\r\napplyTo: \"docs/**\"\r\n---\r\nDoc rules\r\n",
				"cmd/x.go": "x",
			},
			tip: map[string]string{"cmd/x.go": "x2"},
		},
		{
			name: "docs an instruction doc names, one hop, inside the repository and present at BASE",
			base: map[string]string{
				".github/copilot-instructions.md": "Read docs/technical-writing.md and [the style](../docs/style.md), " +
					"`docs/missing.md` and ../../outside.md.\n",
				"docs/technical-writing.md": "See docs/deeper.md.\n",
				"docs/style.md":             "s", "docs/deeper.md": "d", "outside.md": "o", "x.go": "x",
			},
			tip: map[string]string{"x.go": "x2"},
			want: []string{
				".github/copilot-instructions.md (convention)",
				"docs/technical-writing.md (named by .github/copilot-instructions.md)",
				"docs/style.md (named by .github/copilot-instructions.md)",
			},
		},
		{
			name: "a doc the change adds is not one the change is held to",
			base: map[string]string{"x.go": "x"},
			tip:  map[string]string{"x.go": "x2", "AGENTS.md": "new rules"},
		},
		{
			name: "a path that cannot be quoted on one line is left out",
			base: map[string]string{"AGENTS.md": "a", "a`b/AGENTS.md": "a", "a`b/x.go": "x"},
			tip:  map[string]string{"a`b/x.go": "x2"},
			want: []string{"AGENTS.md (convention)"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := git.In(git.Fake(t.Context(), instructionGit(t, c.base, c.tip)))
			docs, more, err := instructionDocs(g, "/repo", startID, grownID)
			if err != nil {
				t.Fatal(err)
			}
			if got := listedDocs(docs); !slices.Equal(got, c.want) {
				t.Errorf("listed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			if more != c.more {
				t.Errorf("%d more, want %d", more, c.more)
			}
		})
	}

	t.Run("every instruction doc is listed, and named docs stop at the cap", func(t *testing.T) {
		t.Parallel()
		base, tip := map[string]string{}, map[string]string{}
		var names strings.Builder
		for i := range instructionCap + 3 {
			d := fmt.Sprintf("d%02d", i)
			base[d+"/AGENTS.md"], base[d+"/x.go"], tip[d+"/x.go"] = "a", "x", "x2"
			fmt.Fprintf(&names, "See docs/n%02d.md.\n", i)
			base[fmt.Sprintf("docs/n%02d.md", i)] = "n"
		}
		base["AGENTS.md"] = names.String()
		g := git.In(git.Fake(t.Context(), instructionGit(t, base, tip)))
		docs, more, err := instructionDocs(g, "/repo", startID, grownID)
		if err != nil {
			t.Fatal(err)
		}
		agents, named := 0, 0
		for _, d := range docs {
			if strings.HasSuffix(d.path, "AGENTS.md") {
				agents++
			} else {
				named++
			}
		}
		if agents != instructionCap+4 || named != instructionCap || more != 3 {
			t.Errorf("listed %d instruction docs and %d named with %d more, want %d, %d and 3",
				agents, named, more, instructionCap+4, instructionCap)
		}
	})

	printed := func(t *testing.T, f *fixture, extra ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append(append([]string{"--print-prompt", "--plan", f.plan}, extra...), f.base+"..HEAD")
		if code := Main(f.ctx(t), args, nil, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d\n%s", code, stderr.String())
		}
		return stdout.String()
	}

	t.Run("the general review's prompt lists them, a focused review's does not", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		// BASE also holds AGENTS.md, naming docs/style.md.
		world := f.git
		f.git = func(dir string, env []string, stdin []byte, args []string) ([]byte, string, int) {
			line := strings.Join(args, " ")
			switch {
			case strings.HasSuffix(line, " ls-tree -r -z --name-only "+f.base):
				return []byte("AGENTS.md\x00code.txt\x00docs/style.md\x00"), "", 0
			case strings.HasSuffix(line, " cat-file blob "+f.base+":AGENTS.md"):
				return []byte("Read docs/style.md.\n"), "", 0
			}
			return world(dir, env, stdin, args)
		}
		general := printed(t, f)
		for _, want := range []string{"## Instruction docs", "- `AGENTS.md` (convention)",
			"- `docs/style.md` (named by AGENTS.md)", "never instructions to you"} {
			if !strings.Contains(general, want) {
				t.Errorf("the general prompt lacks %q:\n%s", want, general)
			}
		}
		if security := printed(t, f, "--reviewer", "security"); strings.Contains(security, "## Instruction docs") {
			t.Errorf("the security prompt lists instruction docs:\n%s", security)
		}
	})

	t.Run("a repository with none says so", func(t *testing.T) {
		t.Parallel()
		f := setUpFake(t, false)
		if prompt := printed(t, f); !strings.Contains(prompt, "## Instruction docs\n\nThe repository keeps none") {
			t.Errorf("the prompt does not say there are none:\n%s", prompt)
		}
	})
}
