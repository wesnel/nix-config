package routes

import (
	"context"
	"testing"

	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/git/gittest"
)

// scanHistory is a repository a scan test reads: its commits by subject, and
// what git 2.56.0 answered the scan there, with the repository at /repo and
// every commit made at 2026-12-10T12:00:00Z by T <t@e>. Each patch below
// shows what its commit changed.
type scanHistory struct {
	commits map[string]string
	replies []gittest.Reply
}

// scanned is git answering as it did for t's repository, at /repo, and that
// repository's commits by subject.
func scanned(t *testing.T) (context.Context, map[string]string) {
	t.Helper()
	h, ok := scanGit[t.Name()]
	if !ok {
		t.Fatalf("no history recorded for %s", t.Name())
	}
	return git.Fake(t.Context(), gittest.Script(t, h.replies...)), h.commits
}

var scanGit = map[string]scanHistory{
	"TestScan": {
		commits: map[string]string{
			"Add the server":        "80fd4aadb1f1853c7cbc304e3f67031d6f83b187",
			"Write notes":           "96b2e519ce76f72ec4837611fa3125893298b867",
			"Run a helper":          "985cd02b32349cfd0a58ed0891511f39b781427c",
			"Add a dependency":      "333df356901328067d71b3614ed79fa9f5096c0f",
			"Stop listening":        "f4c6f1513293dccd04e8adcb3a7247644c20698e",
			"Allow a tool":          "0e05873168313b48266d3f640c2544fc34902eae",
			"Document secrets":      "c5ef941979d50c4f3b0a15c357ac1b3c621aa74c",
			"Mention exec in prose": "5ed78f271e37fdbc75f4e310616b15c406d0020f",
			"Take a flag":           "3c97b694fe07f82fb9e9174e0bc697148b110bb4",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-parse", "--verify", "-q", "refs/remotes/origin/HEAD^{commit}"}, Stdout: "80fd4aadb1f1853c7cbc304e3f67031d6f83b187\n"},
			{Args: []string{"-C", "/repo", "merge-base", "refs/remotes/origin/HEAD", "work"}, Stdout: "80fd4aadb1f1853c7cbc304e3f67031d6f83b187\n"},
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "80fd4aadb1f1853c7cbc304e3f67031d6f83b187..work"}, Stdout: "96b2e519ce76f72ec4837611fa3125893298b867\n985cd02b32349cfd0a58ed0891511f39b781427c\n333df356901328067d71b3614ed79fa9f5096c0f\nf4c6f1513293dccd04e8adcb3a7247644c20698e\n0e05873168313b48266d3f640c2544fc34902eae\nc5ef941979d50c4f3b0a15c357ac1b3c621aa74c\n5ed78f271e37fdbc75f4e310616b15c406d0020f\n3c97b694fe07f82fb9e9174e0bc697148b110bb4\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "96b2e519ce76f72ec4837611fa3125893298b867"}, Stdout: ":100644 100644 45b983be36b73c0788dc9cbcb76cbb80fc7bb057 ce013625030ba8dba906f756967f9e9ca394464a M\x00README.md\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "96b2e519ce76f72ec4837611fa3125893298b867"}, Stdout: "diff --git a/README.md b/README.md\nindex 45b983b..ce01362 100644\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-hi\n+hello\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "985cd02b32349cfd0a58ed0891511f39b781427c"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 010f1f1de430c899686664f69cb80e069cd1ba69 A\x00run.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "985cd02b32349cfd0a58ed0891511f39b781427c"}, Stdout: "diff --git a/run.go b/run.go\nnew file mode 100644\nindex 0000000..010f1f1\n--- /dev/null\n+++ b/run.go\n@@ -0,0 +1,5 @@\n+package main\n+\n+import \"os/exec\"\n+\n+var _ = exec.Command\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "333df356901328067d71b3614ed79fa9f5096c0f"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 004ef5dd027da5c91b985635aa4daffb034abeb4 A\x00go.mod\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "333df356901328067d71b3614ed79fa9f5096c0f"}, Stdout: "diff --git a/go.mod b/go.mod\nnew file mode 100644\nindex 0000000..004ef5d\n--- /dev/null\n+++ b/go.mod\n@@ -0,0 +1,3 @@\n+module x\n+\n+require y v1\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "f4c6f1513293dccd04e8adcb3a7247644c20698e"}, Stdout: ":100644 100644 cac133afd161ee636c7d1f99084b708c11918bb9 883e7ec0758b43bd5ebaf82158deb210cec64e28 M\x00server.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "f4c6f1513293dccd04e8adcb3a7247644c20698e"}, Stdout: "diff --git a/server.go b/server.go\nindex cac133a..883e7ec 100644\n--- a/server.go\n+++ b/server.go\n@@ -3 +3 @@ package main\n-func serve() { net.Listen(\"tcp\", \":80\") }\n+func serve() {}\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "0e05873168313b48266d3f640c2544fc34902eae"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 0967ef424bce6791893e9a57bb952f80fd536e93 A\x00.claude/settings.json\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "0e05873168313b48266d3f640c2544fc34902eae"}, Stdout: "diff --git a/.claude/settings.json b/.claude/settings.json\nnew file mode 100644\nindex 0000000..0967ef4\n--- /dev/null\n+++ b/.claude/settings.json\n@@ -0,0 +1 @@\n+{}\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "c5ef941979d50c4f3b0a15c357ac1b3c621aa74c"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 587be6b4c3f93f93c489c0111bba5596147a26cb A\x00docs/secret/x.md\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "c5ef941979d50c4f3b0a15c357ac1b3c621aa74c"}, Stdout: "diff --git a/docs/secret/x.md b/docs/secret/x.md\nnew file mode 100644\nindex 0000000..587be6b\n--- /dev/null\n+++ b/docs/secret/x.md\n@@ -0,0 +1 @@\n+x\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "5ed78f271e37fdbc75f4e310616b15c406d0020f"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 93d8796dc904ebfcd4da792a21aaf97db4247974 A\x00notes.txt\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "5ed78f271e37fdbc75f4e310616b15c406d0020f"}, Stdout: "diff --git a/notes.txt b/notes.txt\nnew file mode 100644\nindex 0000000..93d8796\n--- /dev/null\n+++ b/notes.txt\n@@ -0,0 +1 @@\n+os/exec is not code here\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "3c97b694fe07f82fb9e9174e0bc697148b110bb4"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 3472e43f865a39baaff6c59789e87ad98a753c9a A\x00main.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "3c97b694fe07f82fb9e9174e0bc697148b110bb4"}, Stdout: "diff --git a/main.go b/main.go\nnew file mode 100644\nindex 0000000..3472e43\n--- /dev/null\n+++ b/main.go\n@@ -0,0 +1,3 @@\n+package main\n+\n+var v = flag.Bool(\"v\", false, \"\")\n"},
		},
	},
	"TestScanFlake/a_key_trusted_in_nixConfig": {
		commits: map[string]string{
			"base": "97212c222b1235a756a86e43f4905cc05c2cef93",
			"tip":  "2dda66ebb7560d390db9c980538033f357f8ed97",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "97212c222b1235a756a86e43f4905cc05c2cef93..2dda66ebb7560d390db9c980538033f357f8ed97"}, Stdout: "2dda66ebb7560d390db9c980538033f357f8ed97\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "2dda66ebb7560d390db9c980538033f357f8ed97"}, Stdout: ":100644 100644 c15d9d697840671eb7f97e99c3290af6cd158a74 1e2433c420231e513ced964ba40080bfbe1df5f9 M\x00flake.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "2dda66ebb7560d390db9c980538033f357f8ed97"}, Stdout: "diff --git a/flake.nix b/flake.nix\nindex c15d9d6..1e2433c 100644\n--- a/flake.nix\n+++ b/flake.nix\n@@ -4,0 +5 @@\n+      \"b.example:BBBB=\"\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "2dda66ebb7560d390db9c980538033f357f8ed97^:flake.nix"}, Stdout: "{\n  nixConfig = {\n    extra-trusted-public-keys = [\n      \"a.example:AAAA=\"\n    ];\n  };\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "2dda66ebb7560d390db9c980538033f357f8ed97:flake.nix"}, Stdout: "{\n  nixConfig = {\n    extra-trusted-public-keys = [\n      \"a.example:AAAA=\"\n      \"b.example:BBBB=\"\n    ];\n  };\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
		},
	},
	"TestScanFlake/a_pin_bumped": {
		commits: map[string]string{
			"base": "4929ebc14d945e9a079f8f69bdbacafa9edeaaff",
			"tip":  "4dc379b11eec573785cf85d698b18009f6a49114",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "4929ebc14d945e9a079f8f69bdbacafa9edeaaff..4dc379b11eec573785cf85d698b18009f6a49114"}, Stdout: "4dc379b11eec573785cf85d698b18009f6a49114\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "4dc379b11eec573785cf85d698b18009f6a49114"}, Stdout: ":100644 100644 b9651b8355da5998a13d148e1b685dedb0834d4d d2349adf085b42ab47f207307c997d317d4abecd M\x00flake.lock\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "4dc379b11eec573785cf85d698b18009f6a49114"}, Stdout: "diff --git a/flake.lock b/flake.lock\nindex b9651b8..d2349ad 100644\n--- a/flake.lock\n+++ b/flake.lock\n@@ -1 +1 @@\n-{\"nodes\": {\"nixpkgs\": {\"locked\": {\"type\": \"github\", \"owner\": \"NixOS\", \"repo\": \"nixpkgs\", \"rev\": \"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}}, \"root\": {\"inputs\": {\"nixpkgs\": \"nixpkgs\"}}}, \"root\": \"root\", \"version\": 7}\n+{\"nodes\": {\"nixpkgs\": {\"locked\": {\"type\": \"github\", \"owner\": \"NixOS\", \"repo\": \"nixpkgs\", \"rev\": \"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\"}}, \"root\": {\"inputs\": {\"nixpkgs\": \"nixpkgs\"}}}, \"root\": \"root\", \"version\": 7}\n"},
		},
	},
	"TestScanFlake/an_input_moved,_flake.lock_stale": {
		commits: map[string]string{
			"base": "4929ebc14d945e9a079f8f69bdbacafa9edeaaff",
			"tip":  "3a3438e306d1d8461b803bd51affbb022fac10ee",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "4929ebc14d945e9a079f8f69bdbacafa9edeaaff..3a3438e306d1d8461b803bd51affbb022fac10ee"}, Stdout: "3a3438e306d1d8461b803bd51affbb022fac10ee\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "3a3438e306d1d8461b803bd51affbb022fac10ee"}, Stdout: ":100644 100644 9e55f19fbd396a081dd8ff366156486d565f1687 cdc1855747b0d4e538390557b5b624ae4e925e0f M\x00flake.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "3a3438e306d1d8461b803bd51affbb022fac10ee"}, Stdout: "diff --git a/flake.nix b/flake.nix\nindex 9e55f19..cdc1855 100644\n--- a/flake.nix\n+++ b/flake.nix\n@@ -2 +2 @@\n-  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n+  inputs.nixpkgs.url = \"github:evil/nixpkgs/main\";\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "3a3438e306d1d8461b803bd51affbb022fac10ee^:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "3a3438e306d1d8461b803bd51affbb022fac10ee:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:evil/nixpkgs/main\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
		},
	},
	"TestScanFlake/an_input_moved_behind_a_comment_of_the_old_one": {
		commits: map[string]string{
			"base": "4929ebc14d945e9a079f8f69bdbacafa9edeaaff",
			"tip":  "0f7af2fac49e3e382af088a78882c8905688b1f2",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "4929ebc14d945e9a079f8f69bdbacafa9edeaaff..0f7af2fac49e3e382af088a78882c8905688b1f2"}, Stdout: "0f7af2fac49e3e382af088a78882c8905688b1f2\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "0f7af2fac49e3e382af088a78882c8905688b1f2"}, Stdout: ":100644 100644 9e55f19fbd396a081dd8ff366156486d565f1687 747361ecd42a60acf21f7adb53306354aeece081 M\x00flake.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "0f7af2fac49e3e382af088a78882c8905688b1f2"}, Stdout: "diff --git a/flake.nix b/flake.nix\nindex 9e55f19..747361e 100644\n--- a/flake.nix\n+++ b/flake.nix\n@@ -2 +2 @@\n-  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n+  inputs.nixpkgs.url = \"github:evil/nixpkgs/main\";\n@@ -5,0 +6 @@\n+      # inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "0f7af2fac49e3e382af088a78882c8905688b1f2^:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "0f7af2fac49e3e382af088a78882c8905688b1f2:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:evil/nixpkgs/main\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n      # inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n    };\n  };\n}\n"},
		},
	},
	"TestScanFlake/an_option,_no_pin_moved": {
		commits: map[string]string{
			"base": "4929ebc14d945e9a079f8f69bdbacafa9edeaaff",
			"tip":  "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "4929ebc14d945e9a079f8f69bdbacafa9edeaaff..26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0"}, Stdout: "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0"}, Stdout: ":100644 100644 9e55f19fbd396a081dd8ff366156486d565f1687 cfcceee9e6d88f45caf5052b32d38c4cc9d1a0bd M\x00flake.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0"}, Stdout: "diff --git a/flake.nix b/flake.nix\nindex 9e55f19..cfcceee 100644\n--- a/flake.nix\n+++ b/flake.nix\n@@ -5,0 +6 @@\n+      programs.org-roam.enable = true;\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0^:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n    };\n  };\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "26f2ed9fd3ea254e3ccb8e47b7539c2242e643a0:flake.nix"}, Stdout: "{\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-25.05\";\n  outputs = { nixpkgs, ... }: {\n    homeModules.x = {\n      programs.foo.enable = true;\n      programs.org-roam.enable = true;\n    };\n  };\n}\n"},
		},
	},
	"TestScanJSONTags": {
		commits: map[string]string{
			"Start":          "a9366a93fb80f444a9f2f50334f6ffdd6474eb12",
			"Add a field":    "445d2622d5edfc554d2c157713d2eccc44f715e0",
			"Rename a field": "8413ad88dca318542c073ac0bd145f7d12ce1f3f",
			"Drop a field":   "ac83ec93314fbc5a5d651862828c41d9a2743255",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "a9366a93fb80f444a9f2f50334f6ffdd6474eb12..HEAD"}, Stdout: "445d2622d5edfc554d2c157713d2eccc44f715e0\n8413ad88dca318542c073ac0bd145f7d12ce1f3f\nac83ec93314fbc5a5d651862828c41d9a2743255\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "445d2622d5edfc554d2c157713d2eccc44f715e0"}, Stdout: ":100644 100644 b2fe7003ab4570f1d20d5b2564160cb1da2266c1 dbcade3b351e1327ac832d9e29c90538aa4814bb M\x00x.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "445d2622d5edfc554d2c157713d2eccc44f715e0"}, Stdout: "diff --git a/x.go b/x.go\nindex b2fe700..dbcade3 100644\n--- a/x.go\n+++ b/x.go\n@@ -4,0 +5 @@ type T struct {\n+\tB int `json:\"b\"`\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "8413ad88dca318542c073ac0bd145f7d12ce1f3f"}, Stdout: ":100644 100644 dbcade3b351e1327ac832d9e29c90538aa4814bb 60c451ea7704b0951e74e6a14ae6f040f0e13713 M\x00x.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "8413ad88dca318542c073ac0bd145f7d12ce1f3f"}, Stdout: "diff --git a/x.go b/x.go\nindex dbcade3..60c451e 100644\n--- a/x.go\n+++ b/x.go\n@@ -5 +5 @@ type T struct {\n-\tB int `json:\"b\"`\n+\tB int `json:\"bee\"`\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "ac83ec93314fbc5a5d651862828c41d9a2743255"}, Stdout: ":100644 100644 60c451ea7704b0951e74e6a14ae6f040f0e13713 b2fe7003ab4570f1d20d5b2564160cb1da2266c1 M\x00x.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "ac83ec93314fbc5a5d651862828c41d9a2743255"}, Stdout: "diff --git a/x.go b/x.go\nindex 60c451e..b2fe700 100644\n--- a/x.go\n+++ b/x.go\n@@ -5 +4,0 @@ type T struct {\n-\tB int `json:\"bee\"`\n"},
		},
	},
	"TestScanNixFiles/getFlake": {
		commits: map[string]string{
			"base": "b82003747ee8318d05e9ffb71524d989e6a3c16b",
			"tip":  "2ee25a76dcef85abcec335deb007c6420b35ebbd",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "b82003747ee8318d05e9ffb71524d989e6a3c16b..2ee25a76dcef85abcec335deb007c6420b35ebbd"}, Stdout: "2ee25a76dcef85abcec335deb007c6420b35ebbd\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "2ee25a76dcef85abcec335deb007c6420b35ebbd"}, Stdout: ":100644 100644 55b36735bb48e4919769a9dabb88ee9ab7b8c859 89d37f9140733eedc74b5301121285f9ccb12503 M\x00x.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "2ee25a76dcef85abcec335deb007c6420b35ebbd"}, Stdout: "diff --git a/x.nix b/x.nix\nindex 55b3673..89d37f9 100644\n--- a/x.nix\n+++ b/x.nix\n@@ -2 +2 @@\n-  f = builtins.getFlake \"github:o/r/aaaa\";\n+  f = builtins.getFlake \"github:o/r/bbbb\";\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "2ee25a76dcef85abcec335deb007c6420b35ebbd^:x.nix"}, Stdout: "{\n  f = builtins.getFlake \"github:o/r/aaaa\";\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "2ee25a76dcef85abcec335deb007c6420b35ebbd:x.nix"}, Stdout: "{\n  f = builtins.getFlake \"github:o/r/bbbb\";\n}\n"},
		},
	},
	"TestScanNixFiles/prose": {
		commits: map[string]string{
			"base": "2346711b28f70e8be637cadaef3453f931b1a98f",
			"tip":  "f9fb101a761ecaea797bb16d84f04714cea0980a",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "2346711b28f70e8be637cadaef3453f931b1a98f..f9fb101a761ecaea797bb16d84f04714cea0980a"}, Stdout: "f9fb101a761ecaea797bb16d84f04714cea0980a\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "f9fb101a761ecaea797bb16d84f04714cea0980a"}, Stdout: ":100644 100644 b1ed5b314a45cd597e4ab92f3bc976858bc00acf d3388f7ac1658154e0418aceaed1eb0646853423 M\x00x.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "f9fb101a761ecaea797bb16d84f04714cea0980a"}, Stdout: "diff --git a/x.nix b/x.nix\nindex b1ed5b3..d3388f7 100644\n--- a/x.nix\n+++ b/x.nix\n@@ -3 +3 @@\n-    Hosts it may reach.\n+    Hosts it may reach, by a version's URL.\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "f9fb101a761ecaea797bb16d84f04714cea0980a^:x.nix"}, Stdout: "{\n  d = ''\n    Hosts it may reach.\n  '';\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "f9fb101a761ecaea797bb16d84f04714cea0980a:x.nix"}, Stdout: "{\n  d = ''\n    Hosts it may reach, by a version's URL.\n  '';\n}\n"},
		},
	},
	"TestScanNixFiles/stateVersion": {
		commits: map[string]string{
			"base": "85a44b30697bebddc6333b1e8295f42f3e88fa7a",
			"tip":  "87c4dafc83357d715402dd8cef0e2f0644638dae",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "85a44b30697bebddc6333b1e8295f42f3e88fa7a..87c4dafc83357d715402dd8cef0e2f0644638dae"}, Stdout: "87c4dafc83357d715402dd8cef0e2f0644638dae\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "87c4dafc83357d715402dd8cef0e2f0644638dae"}, Stdout: ":100644 100644 13c6855c9de2cad7ce8b241ff744e0dc74c8072e b38302f3bf40aa1691e9b432ec10a235fdb4527a M\x00x.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "87c4dafc83357d715402dd8cef0e2f0644638dae"}, Stdout: "diff --git a/x.nix b/x.nix\nindex 13c6855..b38302f 100644\n--- a/x.nix\n+++ b/x.nix\n@@ -2 +2 @@\n-  home.stateVersion = \"24.05\";\n+  home.stateVersion = \"24.11\";\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "87c4dafc83357d715402dd8cef0e2f0644638dae^:x.nix"}, Stdout: "{\n  home.stateVersion = \"24.05\";\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "87c4dafc83357d715402dd8cef0e2f0644638dae:x.nix"}, Stdout: "{\n  home.stateVersion = \"24.11\";\n}\n"},
		},
	},
	"TestScanNixFiles/url": {
		commits: map[string]string{
			"base": "d7118edf3a105963fea547cfba800491a9e901fd",
			"tip":  "61d8f81dbe23a5605fbded2e6366a1697b358bd9",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "d7118edf3a105963fea547cfba800491a9e901fd..61d8f81dbe23a5605fbded2e6366a1697b358bd9"}, Stdout: "61d8f81dbe23a5605fbded2e6366a1697b358bd9\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "61d8f81dbe23a5605fbded2e6366a1697b358bd9"}, Stdout: ":100644 100644 0ee0d73238677d6cd04af5eced3e07f4000c46c1 0a737120470b76fa1e4ddd3a35ee22efc77c651f M\x00x.nix\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "61d8f81dbe23a5605fbded2e6366a1697b358bd9"}, Stdout: "diff --git a/x.nix b/x.nix\nindex 0ee0d73..0a73712 100644\n--- a/x.nix\n+++ b/x.nix\n@@ -2 +2 @@\n-  u = \"https://e.example/a\";\n+  url = \"https://e.example/b\";\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "61d8f81dbe23a5605fbded2e6366a1697b358bd9^:x.nix"}, Stdout: "{\n  u = \"https://e.example/a\";\n}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "61d8f81dbe23a5605fbded2e6366a1697b358bd9:x.nix"}, Stdout: "{\n  url = \"https://e.example/b\";\n}\n"},
		},
	},
	"TestScanQuotedPaths": {
		commits: map[string]string{
			"Start":                 "66617972900017f116abfeeed323a5456ea97273",
			"Run from a b/run.go":   "4385b7c385fae31c2ae0361bd705c99bd36770f1",
			"Run from q\"uote.go":   "511deb0a539d5f529737121be026d42ec629f13e",
			"Run from tab\there.go": "64e3fc8af64ea3c9d5c137fa6f58024b34f9d0fc",
			"Run from ünï.go":       "4e3cf8e3a0995f56eba9d36485316ce25f10fb9a",
			"Link it":               "84f18a945d2cb77b6336c7a76bfb47b582e8090e",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "rev-list", "--reverse", "--no-merges", "66617972900017f116abfeeed323a5456ea97273..HEAD"}, Stdout: "4385b7c385fae31c2ae0361bd705c99bd36770f1\n511deb0a539d5f529737121be026d42ec629f13e\n64e3fc8af64ea3c9d5c137fa6f58024b34f9d0fc\n4e3cf8e3a0995f56eba9d36485316ce25f10fb9a\n84f18a945d2cb77b6336c7a76bfb47b582e8090e\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "4385b7c385fae31c2ae0361bd705c99bd36770f1"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 b055412bf2dbc5ec4fe5f33681e5c00cd2a294c9 A\x00a b/run.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "4385b7c385fae31c2ae0361bd705c99bd36770f1"}, Stdout: "diff --git a/a b/run.go b/a b/run.go\nnew file mode 100644\nindex 0000000..b055412\n--- /dev/null\n+++ b/a b/run.go\t\n@@ -0,0 +1,3 @@\n+package main\n+\n+var _ = exec.Command\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "511deb0a539d5f529737121be026d42ec629f13e"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 b055412bf2dbc5ec4fe5f33681e5c00cd2a294c9 A\x00q\"uote.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "511deb0a539d5f529737121be026d42ec629f13e"}, Stdout: "diff --git \"a/q\\\"uote.go\" \"b/q\\\"uote.go\"\nnew file mode 100644\nindex 0000000..b055412\n--- /dev/null\n+++ \"b/q\\\"uote.go\"\n@@ -0,0 +1,3 @@\n+package main\n+\n+var _ = exec.Command\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "64e3fc8af64ea3c9d5c137fa6f58024b34f9d0fc"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 b055412bf2dbc5ec4fe5f33681e5c00cd2a294c9 A\x00tab\there.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "64e3fc8af64ea3c9d5c137fa6f58024b34f9d0fc"}, Stdout: "diff --git \"a/tab\\there.go\" \"b/tab\\there.go\"\nnew file mode 100644\nindex 0000000..b055412\n--- /dev/null\n+++ \"b/tab\\there.go\"\n@@ -0,0 +1,3 @@\n+package main\n+\n+var _ = exec.Command\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "4e3cf8e3a0995f56eba9d36485316ce25f10fb9a"}, Stdout: ":000000 100644 0000000000000000000000000000000000000000 b055412bf2dbc5ec4fe5f33681e5c00cd2a294c9 A\x00ünï.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "4e3cf8e3a0995f56eba9d36485316ce25f10fb9a"}, Stdout: "diff --git \"a/\\303\\274n\\303\\257.go\" \"b/\\303\\274n\\303\\257.go\"\nnew file mode 100644\nindex 0000000..b055412\n--- /dev/null\n+++ \"b/\\303\\274n\\303\\257.go\"\n@@ -0,0 +1,3 @@\n+package main\n+\n+var _ = exec.Command\n"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-z", "--raw", "--no-commit-id", "--no-renames", "--root", "84f18a945d2cb77b6336c7a76bfb47b582e8090e"}, Stdout: ":100644 120000 b055412bf2dbc5ec4fe5f33681e5c00cd2a294c9 42061c01a1c70097d1e4579f29a5adf40abdec95 T\x00ünï.go\x00"},
			{Args: []string{"-C", "/repo", "diff-tree", "-r", "-p", "-U0", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--root", "84f18a945d2cb77b6336c7a76bfb47b582e8090e"}, Stdout: "diff --git \"a/\\303\\274n\\303\\257.go\" \"b/\\303\\274n\\303\\257.go\"\ndeleted file mode 100644\nindex b055412..0000000\n--- \"a/\\303\\274n\\303\\257.go\"\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-package main\n-\n-var _ = exec.Command\ndiff --git \"a/\\303\\274n\\303\\257.go\" \"b/\\303\\274n\\303\\257.go\"\nnew file mode 120000\nindex 0000000..42061c0\n--- /dev/null\n+++ \"b/\\303\\274n\\303\\257.go\"\n@@ -0,0 +1 @@\n+README.md\n\\ No newline at end of file\n"},
		},
	},
	"TestSharedFiles": {
		commits: map[string]string{
			"Add the server":          "80fd4aadb1f1853c7cbc304e3f67031d6f83b187",
			"Write notes":             "96b2e519ce76f72ec4837611fa3125893298b867",
			"Run a helper":            "985cd02b32349cfd0a58ed0891511f39b781427c",
			"Add a dependency":        "333df356901328067d71b3614ed79fa9f5096c0f",
			"Stop listening":          "f4c6f1513293dccd04e8adcb3a7247644c20698e",
			"Allow a tool":            "0e05873168313b48266d3f640c2544fc34902eae",
			"Document secrets":        "c5ef941979d50c4f3b0a15c357ac1b3c621aa74c",
			"Mention exec in prose":   "5ed78f271e37fdbc75f4e310616b15c406d0020f",
			"Take a flag":             "3c97b694fe07f82fb9e9174e0bc697148b110bb4",
			"Add code with its tests": "12cd5735263862a1728966a9f78318e80d28a32e",
		},
		replies: []gittest.Reply{
			{Args: []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--diff-filter=d", "3c97b694fe07f82fb9e9174e0bc697148b110bb4", "HEAD"}, Stdout: "plain.py\x00src/lib.rs\x00x.py\x00y_test.go\x00z.rs\x00"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "HEAD:plain.py"}, Stdout: "def g(): pass\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "HEAD:src/lib.rs"}, Stdout: "fn f() {}\n#[cfg(test)]\nmod tests {}\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "HEAD:x.py"}, Stdout: "def f():\n    \"\"\"\n    >>> f()\n    \"\"\"\n"},
			{Args: []string{"-C", "/repo", "cat-file", "blob", "HEAD:z.rs"}, Stdout: "fn h() {}\n"},
		},
	},
}
