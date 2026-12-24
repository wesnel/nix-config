package export

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wesnel/agent-tools/internal/plans"
)

func TestPlanPage(t *testing.T) {
	t.Parallel()
	page := func(t *testing.T, c plans.Config, p plans.Plan, now time.Time) string {
		t.Helper()
		data, err := Mirror(outside(t), c, p.File(), now)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// body is what follows the page's header.
	body := func(t *testing.T, page string) string {
		t.Helper()
		_, b, ok := strings.Cut(page, "</header>")
		if !ok {
			t.Fatal("the page has no header")
		}
		return b
	}

	t.Run("every word of the file in its order", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		under(t, p.File(), "** Steps", "Loose text\n*** VERIFIED [#A] First :one:two:\nCLOSED: [2026-10-14 Wed 13:05]\n:PROPERTIES:\n:CUSTOM_ID: S1\n:AFTER: Q1\n:END:\nBody\n:LOGBOOK:\n- Noted\n:END:\n#+caption: Shown\n#+begin_src sh -n\n* echo\n#+end_src\n3. three\n   - nested\n| a | b |\n|---+---|\n| c | d |\n*** Old thing :ARCHIVE:\nKept\n#+unknown\n")
		got := pageWords(body(t, page(t, c, p, day)))
		want := "Loose text VERIFIED S1 First [#A] one two CLOSED: [2026-10-14 Wed 13:05] AFTER Q1 Body LOGBOOK Noted #+caption: Shown src sh -n * echo three nested a b c d Old thing ARCHIVE Archived Kept #+unknown"
		if !strings.Contains(got, want) {
			t.Errorf("page reads\n%s\nwant it to hold\n%s", got, want)
		}
		for _, section := range []string{"Goal Fixture goal", "Steps Loose text"} {
			if !strings.Contains(got, section) {
				t.Errorf("page reads\n%s\nwant it to hold %q", got, section)
			}
		}
		if g, s := strings.Index(got, "Goal"), strings.Index(got, "Steps"); g > s {
			t.Error("sections are out of the file's order")
		}
	})
	t.Run("header names the plan and its status", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		got := page(t, c, p, day)
		if want := "<title>Mirror fixture</title>"; !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
		head, _, _ := strings.Cut(got, "</header>")
		_, head, _ = strings.Cut(head, "<header>")
		if want := "Mirror fixture planning Collected " + day.Format(time.RFC3339); !strings.HasPrefix(pageWords(head), want) {
			t.Errorf("header reads %q, want it to start %q", pageWords(head), want)
		}
		if strings.Contains(pageWords(body(t, got)), "Mirror fixture") {
			t.Error("the title is shown twice")
		}
	})
	t.Run("status is read whatever the case of its name", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		data, err := os.ReadFile(p.File())
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.Replace(string(data), ":STATUS:", ":status:", 1)
		if err := os.WriteFile(p.File(), []byte(lower), 0o600); err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(page(t, c, p, day), "</header>")
		if want := `<b class="todo">planning</b>`; !strings.Contains(head, want) {
			t.Errorf("header is\n%s\nwant it to hold %q", head, want)
		}
	})
	t.Run("forms", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct{ name, org, want string }{
			{"heading", "*** TODO [#B] Do =it= :x:\n:PROPERTIES:\n:CUSTOM_ID: S1\n:END:\n",
				`<h4><b class="todo">TODO</b> <code>S1</code> Do <code>it</code> <small>[#B] x</small></h4>`},
			{"heading with an ID in the old form", "*** TODO Do\n:PROPERTIES:\n:ID: S1\n:END:\nText\n",
				`<code>S1</code> Do</h4>` + "\n<p>Text</p>"},
			{"heading with lower-case properties", "*** TODO Do\n:PROPERTIES:\n:custom_id: S1\n:ID: other\n:after: Q1\n:END:\n",
				`<code>S1</code> Do</h4>` + "\n<dl><dt>ID<dd>other<dt>after<dd>Q1</dl>"},
			{"heading ranks skip none", "***** Five\n******* Seven\n******** Eight\n********* Nine\n**** Four\n***** Five\n",
				"<h4>Five</h4>\n<h5>Seven</h5>\n<h6>Eight</h6>\n<h6>Nine</h6>\n<h4>Four</h4>\n<h5>Five</h5>"},
			{"heading ranks skip none when archived", "*** Old :ARCHIVE:\n***** Under\n", "<summary>Archived</summary>\n<h5>Under</h5>"},
			{"properties", "*** ASK Q\n:PROPERTIES:\n:CUSTOM_ID: Q1\n:RECOMMENDATION: yes\n:END:\n", `<dl><dt>RECOMMENDATION<dd>yes</dl>`},
			{"archived", "*** Old :ARCHIVE:\nKept\n", "<small>ARCHIVE</small></h4>\n<details><summary>Archived</summary>\n<p>Kept</p>\n</details>"},
			{"paragraph keeps its lines", "one\ntwo\n\nthree\n", "<p>one\ntwo</p>\n<p>three</p>"},
			{"numbers as written", "3. three\n4) four\n", `<ol><li value="3"><p>three</p>` + "\n" + `<li value="4"><p>four</p>` + "\n</ol>"},
			{"table scrolls by itself", "| a | b |\n|---+---|\n| c | d |\n",
				`<div class="scroll" role="region" aria-label="Table" tabindex="0"><table><tr><th>a<th>b<tr><td>c<td>d</table></div>`},
			{"block is as written", "#+begin_src sh\n  a =b= https://x.example\n#+end_src\n", "<pre>  a =b= https://x.example</pre>"},
			{"code", "(=a b=) ~c~, x=y= =z", "(<code>a b</code>) <code>c</code>, x=y= =z"},
			{"code holding its own mark", "=a=b= ~c~d~ =e==", "<code>a=b</code> <code>c~d</code> <code>e=</code>"},
			{"web link", "[[https://x.example/a?b=1&c=2][the page]]", `<a href="https://x.example/a?b=1&amp;c=2">the page</a>`},
			{"web address", "See https://x.example/a_(b), (http://y.example).", `See <a href="https://x.example/a_%28b%29">https://x.example/a_(b)</a>, (<a href="http://y.example">http://y.example</a>).`},
			{"other link", "[[id:123][Other plan]] [[file:/a/b.org]]", `<span title="id:123">Other plan</span> <span title="file:/a/b.org">file:/a/b.org</span>`},
			{"script link", "[[javascript:alert(1)][go]] [[ https://x.example][pad]] [[https:x][none]]", `<span title="javascript:alert(1)">go</span> <span title=" https://x.example">pad</span> <span title="https:x">none</span>`},
			{"markup is text", "<b>&amp;</b> *bold* [[", "&lt;b&gt;&amp;amp;&lt;/b&gt; *bold* [["},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				c, p := mirrorFixture(t)
				under(t, p.File(), "** Steps", tt.org+"\n")
				if got := body(t, page(t, c, p, day)); !strings.Contains(got, tt.want) {
					t.Errorf("page body is\n%s\nwant it to hold\n%s", got, tt.want)
				}
			})
		}
	})
	t.Run("only file settings and properties that say where the work is are collapsed", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		under(t, p.File(), "* Plan", "* Other\n:PROPERTIES:\n:RECOMMENDATION: yes\n:HOST: h\n:END:\n")
		under(t, p.File(), "** Steps", "*** TODO Step\n:PROPERTIES:\n:CUSTOM_ID: S1\n:AFTER: Q1\n:END:\n*** Part\n:PROPERTIES:\n:worktree: /w\n:END:\n")
		data, err := os.ReadFile(p.File())
		if err != nil {
			t.Fatal(err)
		}
		before, after, ok := strings.Cut(string(data), "\n* ")
		if !ok {
			t.Fatal("the fixture has no top-level heading")
		}
		if err := os.WriteFile(p.File(), []byte(before+"\nBefore any heading\n* "+after), 0o600); err != nil {
			t.Fatal(err)
		}
		got := body(t, page(t, c, p, day))
		details := regexp.MustCompile(`(?s)<details>.*?</details>`)
		folded := strings.Join(details.FindAllString(got, -1), "")
		inView := details.ReplaceAllString(got, "")
		for _, want := range []string{"<dt>ID", "#+TODO", "<dt>REPOSITORIES", "<dt>STATUS", "<dt>worktree"} {
			if !strings.Contains(folded, want) {
				t.Errorf("%q is not collapsed", want)
			}
		}
		for _, want := range []string{"<dt>AFTER", "<dt>RECOMMENDATION", "Before any heading"} {
			if !strings.Contains(inView, want) {
				t.Errorf("%q is not in view", want)
			}
		}
	})
	t.Run("revision follows the plan file alone", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		first := MirrorRevision([]byte(page(t, c, p, day)))
		if got := MirrorRevision([]byte(page(t, c, p, day.AddDate(0, 2, 0)))); got != first {
			t.Error("a later collection changed the revision")
		}
		if _, err := p.Log(plans.Event{Kind: "observed", Item: p.Name, Summary: "SENTINEL-summary"}, day); err != nil {
			t.Fatal(err)
		}
		logged := page(t, c, p, day)
		if MirrorRevision([]byte(logged)) != first {
			t.Error("an event in the log alone changed the revision")
		}
		if strings.Contains(logged, "SENTINEL") {
			t.Error("the page shows the log")
		}
		under(t, p.File(), "** Steps", "Changed\n")
		if MirrorRevision([]byte(page(t, c, p, day))) == first {
			t.Error("a change of the plan did not change the revision")
		}
	})
	t.Run("hostile text and secrets", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		const key = "-----BEGIN OPENSSH PRIVATE KEY-----\nc2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0\n-----END OPENSSH PRIVATE KEY-----"
		under(t, p.File(), "** Steps", "Text </script><img src=x onerror=alert(1)> "+fakeToken+"\u202e\n"+key+"\n\nThe =wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY= pair, password: =hunter2=\n*** TODO <img src=y>\n:PROPERTIES:\n:CUSTOM_ID: \"><img src=z>\n:END:\n")
		got := page(t, c, p, day)
		for _, bad := range []string{"<img", "<script", "</script>", fakeToken, "\u202e", "c2VjcmV0", "EXAMPLEKEY", "hunter2"} {
			if strings.Contains(got, bad) {
				t.Errorf("unsafe text %q", bad)
			}
		}
		for _, want := range []string{"[REDACTED GitHub token]", "Text </script><img src=x onerror=alert(1)>", "<img src=y>", `"><img src=z>`} {
			if !strings.Contains(html.UnescapeString(got), want) {
				t.Errorf("missing %q", want)
			}
		}
	})
	t.Run("secrets in code markup", func(t *testing.T) {
		t.Parallel()
		const aws = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYKEYEXAMPLE"
		for _, tc := range []struct{ name, in, want string }{
			{"value", "password: =hunter 2= rest", "password: [REDACTED] rest"},
			{"value in tildes", "password: ~hunter 2~ rest", "password: [REDACTED] rest"},
			{"value over a line break", "password: =hunter\n2= rest", "password: [REDACTED] rest"},
			{"name", "=password=: hunter2 rest", "=password=: [REDACTED] rest"},
			{"name in tildes", "~password~: hunter2 rest", "~password~: [REDACTED] rest"},
			{"name and value", "~password~: =hunter 2= rest", "~password~: [REDACTED] rest"},
			{"variable", "Set the variable: =DB_PASSWORD=hunter2= now", "Set the variable: =DB_PASSWORD=[REDACTED] now"},
			{"variable as a name's value", "Set the key: =DB_PASSWORD=hunter2= now", "Set the key: [REDACTED] now"},
			{"curl user", "Use =-u bob:FAKEPW= here", "Use =-u bob:[REDACTED]= here"},
			{"netrc password", "Use =password FAKEPW= here", "Use =password [REDACTED]= here"},
			{"bearer token", "Bearer =abcdef123456= rest", "Bearer [REDACTED] rest"},
			{"two AWS secret keys", "=" + aws + "= =" + aws + "=", "=[REDACTED AWS secret key]= =[REDACTED AWS secret key]="},
			{"AWS secret keys in cells", "|=" + aws + "=|=" + aws + "=|", "|=[REDACTED AWS secret key]=|=[REDACTED AWS secret key]=|"},
			{"private key's BEGIN line", "=-----BEGIN PRIVATE KEY-----=\nMIIEFAKE\n-----END PRIVATE KEY-----\nafter", "=[REDACTED private key]\nafter"},
			{"private key after code", "The =x= one: -----BEGIN PRIVATE KEY-----\nMIIEFAKE\n-----END PRIVATE KEY-----\nafter", "The =x= one: [REDACTED private key]\nafter"},
			{"value beside its colon", "password:=hunter 2= rest", "password:[REDACTED] rest"},
			{"value far from its name", "password:" + strings.Repeat(" ", 300) + "=hunter 2=", "password:" + strings.Repeat(" ", 300) + "[REDACTED]"},
			{"value in a link", "[[file:x][password: =hunter 2=]]", "[[file:x][password: [REDACTED]]]"},
			{"AWS secret key in a link", "[[file:x][=" + aws + "=]]", "[[file:x][=[REDACTED AWS secret key]=]]"},
			{"AWS secret key in bold", "*=" + aws + "=*", "*=[REDACTED AWS secret key]=*"},
			{"AWS secret key in italics", "/=" + aws + "=/", "/=[REDACTED AWS secret key]=/"},
			{"AWS secret key underlined", "_=" + aws + "=_", "_=[REDACTED AWS secret key]=_"},
			{"name whose equals sign reads as markup", "x =y\nAPI_KEY= hunter2 rest", "x =y\nAPI_KEY= [REDACTED] rest"},
			{"name whose closing mark reads as an equals sign", "Use =password= hunter2 here", "Use =password= [REDACTED] here"},
			{"name in tildes before an equals sign", "~API_KEY~=hunter2 rest", "~API_KEY~=[REDACTED] rest"},
			{"two bare AWS secret keys", "password: " + aws + " " + aws, "password: [REDACTED] [REDACTED AWS secret key]"},
			{"value whose equals sign reads as markup", "API_KEY =QUJD= rest", "API_KEY =[REDACTED] rest"},
			{"AWS secret key in curly quotes", "“=" + aws + "=”", "“=[REDACTED AWS secret key]=”"},
			{"colon in the name's markup", "=password:= hunter2 rest", "=password:= [REDACTED] rest"},
			{"flag and value", "=--api-key= =hunter2= rest", "=--api-key= =[REDACTED]= rest"},
			{"netrc line", "=login= =bob= =password= =hunter2=", "=login= =bob= =password= =[REDACTED]="},
			{"header's name", "=Authorization=: Basic aHVudGVy", "=Authorization=: [REDACTED]"},
			{"mysql password", "mysql =-phunter2= db", "mysql =-p[REDACTED]= db"},
			{"key's last line", strings.Repeat("Ab1", 20) + "\nQUJDRA==\n", "[REDACTED key line]\n[REDACTED key line]\n"},
			{"password beside the words PRIVATE KEY", "Use =password FAKEPW PRIVATE KEY block= here", "Use =password [REDACTED] PRIVATE KEY block= here"},
			{"value in curly quotes", "password: “=hunter 2=” rest", "password: [REDACTED]” rest"},
			{"value in bold", "password: *=hunter 2=* rest", "password: [REDACTED]* rest"},
			{"value in parentheses", "password: (=hunter 2=) rest", "password: [REDACTED]) rest"},
			{"named value beside the words PRIVATE KEY", "~password~: hunter2 for the PRIVATE KEY", "~password~: [REDACTED] for the PRIVATE KEY"},
			{"no secret", "Run =go test= if key==x && other==y, or ~a\nb~.", "Run =go test= if key==x && other==y, or ~a\nb~."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := mirrorText(tc.in); got != tc.want {
					t.Errorf("mirrorText(%q) = %q, want %q", tc.in, got, tc.want)
				}
			})
		}
	})
	t.Run("a secret in code markup is redacted to the end of its code", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{
			"password: ", "password:", "=password=: ", "~password~: ", "=password:= ", "~API_KEY=~ ", "API_KEY=",
			"--password ", "=--password= ", "~--password~ ", "login bob password ", "=login= bob =password= ",
			"curl -u bob:", "Cookie: ",
		} {
			for _, value := range []string{
				"~FAKE1 FAKE2~", "~FAKE1\nFAKE2~", "~FAKE1~FAKE2~", "~FAKE1 FAKE2~~",
				"=FAKE1 FAKE2=", "=FAKE1\nFAKE2=", "=FAKE1=FAKE2=", "=FAKE1 FAKE2===",
			} {
				if strings.HasSuffix(name, "=") && value[0] == '=' {
					continue // The two marks side by side are no code.
				}
				in := name + value + " rest\nnext"
				got := mirrorText(in)
				if strings.Contains(got, "FAKE") || !strings.Contains(got, "[REDACTED]") || !strings.HasSuffix(got, "\nnext") {
					t.Errorf("mirrorText(%q) = %q, want the value redacted and the next line kept", in, got)
				}
			}
		}
	})
	t.Run("oversize fails without a partial result", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		under(t, p.File(), "** Steps", strings.Repeat(strings.Repeat("x", 200)+"\n", 1400))
		data, err := Mirror(outside(t), c, p.File(), day)
		if err == nil || !strings.Contains(err.Error(), "256 KiB") || data != nil {
			t.Fatalf("oversize: bytes=%d err=%v", len(data), err)
		}
	})
	t.Run("unreadable source fails without a partial result", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		if err := os.Rename(strings.TrimSuffix(p.File(), ".org")+".log.org", filepath.Join(t.TempDir(), "log")); err != nil {
			t.Fatal(err)
		}
		data, err := Mirror(outside(t), c, p.File(), day)
		if err == nil || data != nil {
			t.Fatalf("missing source: bytes=%d err=%v", len(data), err)
		}
	})
	t.Run("every step and list item is shown however many", func(t *testing.T) {
		t.Parallel()
		c, p := mirrorFixture(t)
		var items, steps strings.Builder
		for i := 1; i <= 505; i++ {
			fmt.Fprintf(&items, "- Item marker %d\n", i)
			fmt.Fprintf(&steps, "*** TODO Step marker %d\n:PROPERTIES:\n:CUSTOM_ID: S%d\n:END:\n", i, i)
		}
		under(t, p.File(), "** Steps", items.String()+steps.String())
		got := page(t, c, p, day)
		for _, marker := range []string{"Item marker", "Step marker"} {
			if n := strings.Count(got, marker); n != 505 {
				t.Errorf("%q shown %d times, want 505", marker, n)
			}
		}
	})
}

var (
	pageTag   = regexp.MustCompile(`<[^>]*>`)
	pageSpace = regexp.MustCompile(`\s+`)
)

// pageWords is what a reader reads of page's HTML, a space between words.
func pageWords(page string) string {
	return strings.TrimSpace(pageSpace.ReplaceAllString(html.UnescapeString(pageTag.ReplaceAllString(page, " ")), " "))
}
