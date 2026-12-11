package pushguard

import "github.com/wesnel/agent-tools/internal/git/gittest"

// forkCommits are TestCheck's checkout's commits by subject.
var forkCommits = map[string]string{
	"public base":    "0988cd306f0d34f7205562b7076e8d8054d44184",
	"private work":   "08fb61099a27e60c8716962a614d78a32d914d3f",
	"new public fix": "ba1b234f5daaa3c3f68ca989a689c83bc14e0651",
}

// recorded is each test's history, by the test's name.
var recorded = map[string]history{
	"TestCheck/allowed_for_another_repository": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Stdout: "org/public\n"},
			{Args: []string{"remote"}, Stdout: "mirror\norigin\nupstream\n"},
			{Args: []string{"remote", "get-url", "mirror"}, Stdout: "git@git.sr.ht:~me/mirror\n"},
			{Args: []string{"remote", "get-url", "origin"}, Stdout: "git@github.com:org/private.git\n"},
			{Args: []string{"remote", "get-url", "upstream"}, Stdout: "https://github.com/org/public\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*"}, Stdout: "08fb61099a27e60c8716962a614d78a32d914d3f\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*", "--remotes=origin/*"}},
			{Args: []string{"log", "-1", "--format=%h %s", "08fb61099a27e60c8716962a614d78a32d914d3f"}, Stdout: "08fb610 private work\n"},
		},
	},
	"TestCheck/allowed_for_this_repository": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Stdout: "org/other-public\n"},
		},
	},
	"TestCheck/deleting_a_branch": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
			{Args: []string{"cat-file", "-e", "08fb61099a27e60c8716962a614d78a32d914d3f^{commit}"}},
		},
	},
	"TestCheck/new_work_on_public_history": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
			{Args: []string{"remote"}, Stdout: "mirror\norigin\nupstream\n"},
			{Args: []string{"remote", "get-url", "mirror"}, Stdout: "git@git.sr.ht:~me/mirror\n"},
			{Args: []string{"remote", "get-url", "origin"}, Stdout: "git@github.com:org/private.git\n"},
			{Args: []string{"remote", "get-url", "upstream"}, Stdout: "https://github.com/org/public\n"},
			{Args: []string{"rev-list", "ba1b234f5daaa3c3f68ca989a689c83bc14e0651", "--not", "--remotes=upstream/*"}, Stdout: "ba1b234f5daaa3c3f68ca989a689c83bc14e0651\n"},
			{Args: []string{"rev-list", "ba1b234f5daaa3c3f68ca989a689c83bc14e0651", "--not", "--remotes=upstream/*", "--remotes=origin/*"}, Stdout: "ba1b234f5daaa3c3f68ca989a689c83bc14e0651\n"},
		},
	},
	"TestCheck/private_history_to_a_public_repository": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
			{Args: []string{"remote"}, Stdout: "mirror\norigin\nupstream\n"},
			{Args: []string{"remote", "get-url", "mirror"}, Stdout: "git@git.sr.ht:~me/mirror\n"},
			{Args: []string{"remote", "get-url", "origin"}, Stdout: "git@github.com:org/private.git\n"},
			{Args: []string{"remote", "get-url", "upstream"}, Stdout: "https://github.com/org/public\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*"}, Stdout: "08fb61099a27e60c8716962a614d78a32d914d3f\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*", "--remotes=origin/*"}},
			{Args: []string{"log", "-1", "--format=%h %s", "08fb61099a27e60c8716962a614d78a32d914d3f"}, Stdout: "08fb610 private work\n"},
		},
	},
	"TestCheck/private_history_to_upstream": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
			{Args: []string{"remote"}, Stdout: "mirror\norigin\nupstream\n"},
			{Args: []string{"remote", "get-url", "mirror"}, Stdout: "git@git.sr.ht:~me/mirror\n"},
			{Args: []string{"remote", "get-url", "origin"}, Stdout: "git@github.com:org/private.git\n"},
			{Args: []string{"remote", "get-url", "upstream"}, Stdout: "https://github.com/org/public\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*"}, Stdout: "08fb61099a27e60c8716962a614d78a32d914d3f\n"},
			{Args: []string{"rev-list", "08fb61099a27e60c8716962a614d78a32d914d3f", "--not", "--remotes=upstream/*", "--remotes=origin/*"}},
			{Args: []string{"log", "-1", "--format=%h %s", "08fb61099a27e60c8716962a614d78a32d914d3f"}, Stdout: "08fb610 private work\n"},
		},
	},
	"TestCheck/to_a_host_other_than_GitHub": {
		commits: forkCommits,
		replies: []gittest.Reply{},
	},
	"TestCheck/to_the_private_repository_itself": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
		},
	},
	"TestCheck/visibility_unknown": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
		},
	},
	"TestCheckUnsigned/allowance_turned_off": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Stdout: "false\n"},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "8426329fd433b51d7bf7575df8e46e9489b5a2cd^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "8426329fd433b51d7bf7575df8e46e9489b5a2cd", "--not", "--remotes=origin/*"}, Stdout: "8426329fd433b51d7bf7575df8e46e9489b5a2cd\x008426329 mine\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "8426329fd433b51d7bf7575df8e46e9489b5a2cd commit 215\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\nmine\n\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "8426329fd433b51d7bf7575df8e46e9489b5a2cd\n",
		},
	},
	"TestCheckUnsigned/allowed_for_this_push": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Stdout: "true\n"},
		},
	},
	"TestCheckUnsigned/annotated_tag": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"tagged":             "d543b116c403cc2aea7ef6f7d31f5324c5d70b77",
			"tag v1":             "6af55901d6c6c9f4f4173abbd084c490d8c1eb9f",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "6af55901d6c6c9f4f4173abbd084c490d8c1eb9f^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "6af55901d6c6c9f4f4173abbd084c490d8c1eb9f", "--not", "--remotes=origin/*"}, Stdout: "d543b116c403cc2aea7ef6f7d31f5324c5d70b77\x00d543b11 tagged\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "d543b116c403cc2aea7ef6f7d31f5324c5d70b77 commit 217\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\ntagged\n\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "d543b116c403cc2aea7ef6f7d31f5324c5d70b77\n",
		},
	},
	"TestCheckUnsigned/bad_signature": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "468efee264096000112ded516f1060e3af0c6d2c",
			"forged":             "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b", "--not", "--remotes=origin/*"}, Stdout: "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b\x00e4b1a31 forged\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgP9G8KfSzG/+epKshn6Mu0CBT0R\n +dLEvcgQztGm20Mi4AAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQKy9HurtXA/yWAGQfm5xq8/VFyuZPu6HJ3c3vU3yDcSDetsXo0K2z7mJnEWicfIJQu\n 7/aenC2FnvQDOkBKxIMwA=\n -----END SSH SIGNATURE-----\n\nforged\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b B\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "e4b1a31cd33c54ddf14800bc4bc12225ed8a8a6b\n",
		},
	},
	"TestCheckUnsigned/deleting_a_branch": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "8426329fd433b51d7bf7575df8e46e9489b5a2cd^{commit}"}},
		},
	},
	"TestCheckUnsigned/history_another_remote_holds": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "0277bb790446b321fa9c8b6354927773db0b17aa",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "0277bb790446b321fa9c8b6354927773db0b17aa^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"remote", "get-url", "--all", "origin"}, Stdout: "git@github.com:org/repo.git\n"},
			{Args: []string{"remote", "get-url", "--all", "--push", "origin"}, Stdout: "git@github.com:org/repo.git\ngit@git.sr.ht:~me/repo\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "0277bb790446b321fa9c8b6354927773db0b17aa", "--not"}, Stdout: "0277bb790446b321fa9c8b6354927773db0b17aa\x000277bb7 signed\x00operator@example.com\n30fcb3003523533cfc2ee6862e2e6187d960d676\x0030fcb30 published unsigned\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "0277bb790446b321fa9c8b6354927773db0b17aa commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgw/sNOcOJ7G0n397Hwgk4HkGhvd\n OllK822s3+fbeFn2wAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQOWqhk8NxprV5qt/EBMHW2PfAirmc+bybkQKksxJM2B2IFH75BKJY13Yj0tJCag2uZ\n 8nJLXAHJJcTpnB3kZ00A8=\n -----END SSH SIGNATURE-----\n\nsigned\n\n30fcb3003523533cfc2ee6862e2e6187d960d676 commit 181\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\npublished unsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "0277bb790446b321fa9c8b6354927773db0b17aa G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "0277bb790446b321fa9c8b6354927773db0b17aa\n30fcb3003523533cfc2ee6862e2e6187d960d676\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "0277bb790446b321fa9c8b6354927773db0b17aa\n",
		},
	},
	"TestCheckUnsigned/history_the_remote's_tracking_refs_hold,_by_push_URL": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "6d771f49f07eb842f39bf46697aa1dd5cb971a6a",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "6d771f49f07eb842f39bf46697aa1dd5cb971a6a^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"remote", "get-url", "--all", "origin"}, Stdout: "git@github.com:org/repo.git\n"},
			{Args: []string{"remote", "get-url", "--all", "--push", "origin"}, Stdout: "git@github.com:org/repo.git\ngit@git.sr.ht:~me/repo\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "6d771f49f07eb842f39bf46697aa1dd5cb971a6a", "--not", "--remotes=origin/*"}, Stdout: "6d771f49f07eb842f39bf46697aa1dd5cb971a6a\x006d771f4 signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "6d771f49f07eb842f39bf46697aa1dd5cb971a6a commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgM92Oe3OwXLK9vgRikPpLQQwud6\n q2o+vPUySmeE4lvDIAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQJTOYIeCWQmddoFub8jZMQ/BIsbZyWpmIU5sjYXSsqyqzuk631KaaDSieUm4P9m7Yu\n 9L0ibaoMmfuU+buiLsyg0=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "6d771f49f07eb842f39bf46697aa1dd5cb971a6a G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "6d771f49f07eb842f39bf46697aa1dd5cb971a6a\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "6d771f49f07eb842f39bf46697aa1dd5cb971a6a\n",
		},
	},
	"TestCheckUnsigned/history_the_remote's_tracking_refs_hold,_by_remote_name": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "dcadfddec640eda9c2632631f6d22209203a84a4",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "dcadfddec640eda9c2632631f6d22209203a84a4^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "dcadfddec640eda9c2632631f6d22209203a84a4", "--not", "--remotes=origin/*"}, Stdout: "dcadfddec640eda9c2632631f6d22209203a84a4\x00dcadfdd signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "dcadfddec640eda9c2632631f6d22209203a84a4 commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgCKQOEqKZA9EZfKMft0x12W1AdD\n i0hgFSeubVQ3Ruf58AAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQBT/mzUtvQ+jevj9Ye7o9ROxIKMKeUhE58gaEKEiJmKkjDFgMj18tW3VXsUbBG7ZYf\n qeDVE+bRP/0lufZcP1nQM=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "dcadfddec640eda9c2632631f6d22209203a84a4 G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "dcadfddec640eda9c2632631f6d22209203a84a4\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "dcadfddec640eda9c2632631f6d22209203a84a4\n",
		},
	},
	"TestCheckUnsigned/no_identity_configured": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Code: 1},
		},
	},
	"TestCheckUnsigned/own_address_in_another_case": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "b66f4ba312f0812f10500fea95944b7067a7f6b2",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "b66f4ba312f0812f10500fea95944b7067a7f6b2^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "b66f4ba312f0812f10500fea95944b7067a7f6b2", "--not", "--remotes=origin/*"}, Stdout: "b66f4ba312f0812f10500fea95944b7067a7f6b2\x00b66f4ba mine\x00OPERATOR@EXAMPLE.COM\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "b66f4ba312f0812f10500fea95944b7067a7f6b2 commit 215\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <OPERATOR@EXAMPLE.COM> 1796904000 +0000\n\nmine\n\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "b66f4ba312f0812f10500fea95944b7067a7f6b2\n",
		},
	},
	"TestCheckUnsigned/own_signed_commit": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "c77251216453bf4c30cfd3515b33e0a977f04aa8",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "c77251216453bf4c30cfd3515b33e0a977f04aa8^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "c77251216453bf4c30cfd3515b33e0a977f04aa8", "--not", "--remotes=origin/*"}, Stdout: "c77251216453bf4c30cfd3515b33e0a977f04aa8\x00c772512 mine\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "c77251216453bf4c30cfd3515b33e0a977f04aa8 commit 521\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAg67wOCdk/qGVWESayEbOIDo2SUq\n aWvpzjkm5vG8OaGZgAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQK1c9URFFdTa6PBYsd3ziIhfsV0zBAL3wZrk2EoyclyvESIPcN7fH/NrG8rk3Xuosd\n o8uu/XJwwb3FD6fCmQCAA=\n -----END SSH SIGNATURE-----\n\nmine\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "c77251216453bf4c30cfd3515b33e0a977f04aa8 G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "c77251216453bf4c30cfd3515b33e0a977f04aa8\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "c77251216453bf4c30cfd3515b33e0a977f04aa8\n",
		},
	},
	"TestCheckUnsigned/own_unsigned_commit": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "8426329fd433b51d7bf7575df8e46e9489b5a2cd^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "8426329fd433b51d7bf7575df8e46e9489b5a2cd", "--not", "--remotes=origin/*"}, Stdout: "8426329fd433b51d7bf7575df8e46e9489b5a2cd\x008426329 mine\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "8426329fd433b51d7bf7575df8e46e9489b5a2cd commit 215\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\nmine\n\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "8426329fd433b51d7bf7575df8e46e9489b5a2cd\n",
		},
	},
	"TestCheckUnsigned/signed_where_this_machine_cannot_verify_it": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a", "--not", "--remotes=origin/*"}, Stdout: "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a\x005e9ffd1 signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAg+aIbE30FnVcNIkxGorIetZ3KGK\n ZiV474HcSSB2lUw+YAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQIT3F9KtH23Q93TsiWE/+R9xNbDsorBzQh9xdPQ9+2LAl9L5gHCkJFra4PMvk+PQd+\n u7LO969NWlgff5Y8CMtAM=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a N\n", Stderr: "error: gpg.ssh.allowedSignersFile needs to be configured and exist for ssh signature verification\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "5e9ffd1abca9d52b80a8d28c9f7ad5823395b98a\n",
		},
	},
	"TestCheckUnsigned/someone_else's_unsigned_commit": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"theirs":             "adb88abf0fb8bca1bd55bcb2800ea2d78a056319",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "adb88abf0fb8bca1bd55bcb2800ea2d78a056319^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "adb88abf0fb8bca1bd55bcb2800ea2d78a056319", "--not", "--remotes=origin/*"}, Stdout: "adb88abf0fb8bca1bd55bcb2800ea2d78a056319\x00adb88ab theirs\x00other@example.com\n"},
		},
	},
	"TestCheckUnsigned/tag_of_a_tree": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"tree":               "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "4b825dc642cb6eb9a060e54bf8d69288fbee4904^{commit}"}, Stderr: "error: 4b825dc642cb6eb9a060e54bf8d69288fbee4904^{commit}: expected commit type, but the object dereferences to tree type\nfatal: Not a valid object name 4b825dc642cb6eb9a060e54bf8d69288fbee4904^{commit}\n", Code: 128},
		},
	},
	"TestCheckUnsigned/the_operator's,_committed_by_someone_else": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"rebased":            "a3e72a99077f091423588ce6462ecb7c25d3baac",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "a3e72a99077f091423588ce6462ecb7c25d3baac^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "a3e72a99077f091423588ce6462ecb7c25d3baac", "--not", "--remotes=origin/*"}, Stdout: "a3e72a99077f091423588ce6462ecb7c25d3baac\x00a3e72a9 rebased\x00other@example.com\n"},
		},
	},
	"TestCheckUnsigned/theirs,_committed_by_the_operator": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"picked":             "8a6ab34d83703e494cb5820aac451892ee3915ca",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "8a6ab34d83703e494cb5820aac451892ee3915ca^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "8a6ab34d83703e494cb5820aac451892ee3915ca", "--not", "--remotes=origin/*"}, Stdout: "8a6ab34d83703e494cb5820aac451892ee3915ca\x008a6ab34 picked\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "8a6ab34d83703e494cb5820aac451892ee3915ca commit 214\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <other@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\npicked\n\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "8a6ab34d83703e494cb5820aac451892ee3915ca\n",
		},
	},
	"TestCheckUnsigned/to_a_file_URL": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{},
	},
	"TestCheckUnsigned/to_a_path_on_this_machine": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"mine":               "8426329fd433b51d7bf7575df8e46e9489b5a2cd",
		},
		replies: []gittest.Reply{},
	},
	"TestCheckUnsigned/unsigned_commit_the_remote_ref_already_has": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"pushed before":      "3c0c5dec3be369fdf4c33e96cec241cfe9c043e6",
			"signed":             "48e77fc6b8cf107b13699821decf2008b68789ec",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "48e77fc6b8cf107b13699821decf2008b68789ec^{commit}"}},
			{Args: []string{"cat-file", "-e", "3c0c5dec3be369fdf4c33e96cec241cfe9c043e6^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "48e77fc6b8cf107b13699821decf2008b68789ec", "--not", "3c0c5dec3be369fdf4c33e96cec241cfe9c043e6", "--remotes=origin/*"}, Stdout: "48e77fc6b8cf107b13699821decf2008b68789ec\x0048e77fc signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "48e77fc6b8cf107b13699821decf2008b68789ec commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 3c0c5dec3be369fdf4c33e96cec241cfe9c043e6\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgK7pszufCDK7yKDJHFoy+QfDdiT\n ywYhmVA5VNhmfcbBQAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQExKod8QuH3KbYBOsBeckoViWYa2XxWJ1Jrk86syZt2gWkIO1lwu86kN27EdyKwc8m\n TJ4nAtssC2xXGun+W06AU=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "48e77fc6b8cf107b13699821decf2008b68789ec G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "48e77fc6b8cf107b13699821decf2008b68789ec\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "48e77fc6b8cf107b13699821decf2008b68789ec\n",
		},
	},
	"TestCheckUnsigned/unsigned_commits_replaced_by_signed_ones": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"unsigned":           "7a619a46c21cbfb30c1dd6bfa3e7e70c6c66ac09",
			"signed":             "facfa59753c47432b8eb781c854f0c13a023ae7e",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "facfa59753c47432b8eb781c854f0c13a023ae7e^{commit}"}},
			{Args: []string{"cat-file", "-e", "7a619a46c21cbfb30c1dd6bfa3e7e70c6c66ac09^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "facfa59753c47432b8eb781c854f0c13a023ae7e", "--not", "7a619a46c21cbfb30c1dd6bfa3e7e70c6c66ac09", "--remotes=origin/*"}, Stdout: "facfa59753c47432b8eb781c854f0c13a023ae7e\x00facfa59 signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "facfa59753c47432b8eb781c854f0c13a023ae7e commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgtpoIFkRHiHN1jjBaNFUOuZmdvt\n j9ugy/xTkSbYzxDlcAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQCwKoSkW5p0M24TAwdQUnHdAuMayJzaZzXyAD8vgQQdjcwyZZMprVrhuaO+FgHDiMv\n dA6sG6upBO1HeFQgTF1AU=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "facfa59753c47432b8eb781c854f0c13a023ae7e G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "facfa59753c47432b8eb781c854f0c13a023ae7e\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "facfa59753c47432b8eb781c854f0c13a023ae7e\n",
		},
	},
	"TestCheckUnsignedReason": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"first change":       "e379c3a3c5aa0a0c2837b916b9546650451513d2",
			"signed change":      "718b97b87e031df968c07281c4088562aac11d50",
			"second change":      "32992c132af7a653a3c10c203eb6f868c04584f2",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "32992c132af7a653a3c10c203eb6f868c04584f2^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "32992c132af7a653a3c10c203eb6f868c04584f2", "--not", "--remotes=origin/*"}, Stdout: "32992c132af7a653a3c10c203eb6f868c04584f2\x0032992c1 second change\x00operator@example.com\n718b97b87e031df968c07281c4088562aac11d50\x00718b97b signed change\x00operator@example.com\ne379c3a3c5aa0a0c2837b916b9546650451513d2\x00e379c3a first change\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "32992c132af7a653a3c10c203eb6f868c04584f2 commit 221\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 718b97b87e031df968c07281c4088562aac11d50\nauthor Operator <other@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\nsecond change\n\n718b97b87e031df968c07281c4088562aac11d50 commit 530\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent e379c3a3c5aa0a0c2837b916b9546650451513d2\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgj6Yw7IeWNOlw+1UXzJnGJWSCKB\n r5vI5usCuLMAOCi6AAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQOTwJ4IcbUkpvZSs8agbPc+6ZW84EzyK+1HOdQ91hV1o7ibgIA3EFNCpV/Ac0clvOU\n 3pCP2Dh1fSVyAKJOPckAI=\n -----END SSH SIGNATURE-----\n\nsigned change\n\ne379c3a3c5aa0a0c2837b916b9546650451513d2 commit 223\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\n\nfirst change\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "718b97b87e031df968c07281c4088562aac11d50 G\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "32992c132af7a653a3c10c203eb6f868c04584f2\n718b97b87e031df968c07281c4088562aac11d50\ne379c3a3c5aa0a0c2837b916b9546650451513d2\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "718b97b87e031df968c07281c4088562aac11d50\n",
		},
	},
	"TestCheckUnsignedTimeout": {
		commits: map[string]string{
			"published unsigned": "30fcb3003523533cfc2ee6862e2e6187d960d676",
			"signed":             "ba59439f8dc26cfc36473912889bd5fa3908ac3b",
		},
		replies: []gittest.Reply{
			{Args: []string{"config", "--type=bool", "--get", "push-guard.allowUnsigned"}, Code: 1},
			{Args: []string{"config", "--get", "user.email"}, Stdout: "operator@example.com\n"},
			{Args: []string{"cat-file", "-e", "ba59439f8dc26cfc36473912889bd5fa3908ac3b^{commit}"}},
			{Args: []string{"remote"}, Stdout: "origin\n"},
			{Args: []string{"log", "--format=%H%x00%h %s%x00%ce", "ba59439f8dc26cfc36473912889bd5fa3908ac3b", "--not", "--remotes=origin/*"}, Stdout: "ba59439f8dc26cfc36473912889bd5fa3908ac3b\x00ba59439 signed\x00operator@example.com\n"},
			{Args: []string{"cat-file", "--batch"}, Stdout: "ba59439f8dc26cfc36473912889bd5fa3908ac3b commit 523\ntree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent 30fcb3003523533cfc2ee6862e2e6187d960d676\nauthor Operator <operator@example.com> 1796904000 +0000\ncommitter Operator <operator@example.com> 1796904000 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lHAAAAAQAAADMAAAALc3NoLWVkMjU1MTkAAAAgbVWcXT1mUMD1QLzL1tldZJwV9Q\n RDCVFN+NVigah6CtcAAAADZ2l0AAAAAAAAAAZzaGE1MTIAAABTAAAAC3NzaC1lZDI1NTE5\n AAAAQEW5Xz1y8SOyiaK942C1xdwAp0y4PPoTfhlOzfGKflwcxe2pF0Ci4v/904pZ22uYSP\n jSh2n+cm4iDtzLMJz0lQ8=\n -----END SSH SIGNATURE-----\n\nsigned\n\n"},
			{Args: []string{"log", "--no-walk=unsorted", "--stdin", "--format=%H %G?"}, Stdout: "ba59439f8dc26cfc36473912889bd5fa3908ac3b B\n"},
		},
		stdin: map[string]string{
			"cat-file --batch": "ba59439f8dc26cfc36473912889bd5fa3908ac3b\n",
			"log --no-walk=unsorted --stdin --format=%H %G?": "ba59439f8dc26cfc36473912889bd5fa3908ac3b\n",
		},
	},
	"TestGitHub": {
		commits: forkCommits,
		replies: []gittest.Reply{
			{Args: []string{"config", "--get-all", "push-guard.allowPublic"}, Code: 1},
		},
	},
}
