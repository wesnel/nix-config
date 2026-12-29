# The operator's way into a review loop: an ordinary session of the harness
# they choose, held by its sandbox and the baseline guard like any other,
# with explicit push permission in its environment, which agent-pr gates pushes
# on. `claude-review-loop` is `review-loop --harness claude`, by the name it
# is run as. The guard refuses both, and any setting of PR_LOOP_SESSION or
# PR_LOOP_PUSH, to agents.
{
  lib,
  pkgs,
}: let
  loopTools = [
    "agent_pr_ci"
    "agent_pr_draft_comment"
    "agent_pr_end"
    "agent_pr_link"
    "agent_pr_list"
    "agent_pr_logs"
    "agent_pr_merge_preview"
    "agent_pr_publication_status"
    "agent_pr_open"
    "agent_pr_push"
    "agent_pr_reply"
    "agent_pr_request"
    "agent_pr_sign_check"
    "agent_pr_stack"
    "agent_pr_status"
    "agent_pr_threads"
    "agent_pr_wait"
    "agent_review"
    "agent_review_ask"
    "agent_review_settle"
    "agent_review_show"
    "github_file"
    "github_pr_diff"
    "github_pr_view"
    "github_profile"
  ];
  approvalArgs = lib.concatMapStringsSep " " (tool: "-c ${lib.escapeShellArg "mcp_servers.agent_ops.tools.${tool}.approval_mode=\"approve\""}") loopTools;
  # "$defaults" is literal: Claude Code splices its own auto-mode rules in
  # there.
  claudeSettings = builtins.toJSON {
    env.PR_LOOP_SESSION = "1";
    permissions.allow = ["Bash(agent-pr *)"];
    autoMode.environment = [
      "$defaults"
      "This is the operator's review-loop session over the pull requests it was started for. Its GitHub writes go through `agent-pr`; pushing requires the loop's explicit permission, PR_LOOP_PUSH."
    ];
  };

  launcher = pkgs.writeShellApplication {
    name = "review-loop";
    runtimeInputs = [pkgs.jq];
    text = ''
      usage() {
        echo "usage: review-loop --harness claude|codex [--push] PR..." >&2
        echo "       claude-review-loop [--push] PR..." >&2
        exit 2
      }
      if [[ "''${0##*/}" == claude-review-loop ]]; then
        harness=claude
      else
        [[ "''${1-}" == --harness && $# -ge 2 ]] || usage
        harness=$2
        shift 2
      fi
      case "$harness" in
        claude | codex) ;;
        *) usage ;;
      esac
      push=0
      if [[ "''${1-}" == --push ]]; then
        push=1
        shift
      fi
      [[ $# -gt 0 ]] || usage
      for pr in "$@"; do
        [[ "$pr" =~ ^#?[1-9][0-9]*$ ]] || usage
      done
      if [[ "$push" == 1 ]]; then
        viewer=$(gh api user --jq .login)
        for pr in "$@"; do
          author=$(gh pr view "$pr" --json author --jq .author.login)
          if [[ -z "$viewer" || "$author" != "$viewer" ]]; then
            echo "review-loop: --push requires every PR to be authored by the viewer" >&2
            exit 2
          fi
        done
      fi
      export PR_LOOP_SESSION=1 PR_LOOP_PUSH="$push"
      case "$harness" in
        claude)
          # shellcheck disable=SC2016
          settings=$(jq -c --arg push "$push" '.env.PR_LOOP_PUSH = $push' <<<${lib.escapeShellArg claudeSettings})
          exec claude --settings "$settings" --permission-mode auto "/review-loop $*"
          ;;
        codex)
          # --no-daemon: a shared background server would run the loop's
          # commands in its own environment, without the loop's variables.
          exec codex --no-daemon \
            -c 'shell_environment_policy.set.PR_LOOP_SESSION="1"' \
            -c "shell_environment_policy.set.PR_LOOP_PUSH=\"$push\"" \
            ${approvalArgs} \
            "\$review-loop Run the operator's review loop on these pull requests: $*"
          ;;
      esac
    '';
  };

  mkReviewLoop = {
    postBuild ? "",
  }:
    pkgs.symlinkJoin {
      name = "review-loop";
      paths = [launcher];
      postBuild = "ln -s review-loop $out/bin/claude-review-loop\n" + postBuild;
    };

  # The launcher under test, with a claude and a codex that print what they
  # were given: a test never starts a signed-in session.
  tests = let
    fake = name:
      pkgs.writeShellScriptBin name ''
        printf '%s\n' "$PR_LOOP_SESSION" "$PR_LOOP_PUSH" "$@"
        exit "''${REVIEW_LOOP_TEST_EXIT:-0}"
      '';
    fakeGH = pkgs.writeShellScriptBin "gh" ''
      printf '%s\n' "$*" >>gh-calls
      [[ "''${REVIEW_LOOP_GH_FAIL:-0}" == 0 ]] || exit 1
      case "$1:$2" in
        api:user) echo me ;;
        pr:view) echo "''${REVIEW_LOOP_AUTHOR:-me}" ;;
        *) exit 1 ;;
      esac
    '';
    bin = "${mkReviewLoop {}}/bin";
  in
    pkgs.runCommand "review-loop-tests" {nativeBuildInputs = [pkgs.jq];} ''
      export PATH=${fake "claude"}/bin:${fake "codex"}/bin:${fakeGH}/bin:$PATH
      for launch in "${bin}/review-loop --harness claude" "${bin}/claude-review-loop"; do
        out_=$($launch 12 '#13')
        [[ "$(sed -n 1,3p <<<"$out_")" == $'1\n0\n--settings' ]]
        [[ ! -e gh-calls ]]
        jq -e '.env == {PR_LOOP_SESSION: "1", PR_LOOP_PUSH: "0"}
          and .permissions.allow == ["Bash(agent-pr *)"]
          and .autoMode.environment[0] == "$defaults"' <<<"$(sed -n 4p <<<"$out_")"
        [[ "$(sed -n 5,7p <<<"$out_")" == $'--permission-mode\nauto\n/review-loop 12 #13' ]]
      done
      for push in 0 1; do
        : >gh-calls
        flags=()
        [[ "$push" == 0 ]] || flags=(--push)
        out_=$(${bin}/review-loop --harness codex "''${flags[@]}" 12 '#13' 2>err)
        expected=$(printf '%s\n' 1 "$push" --no-daemon \
          -c 'shell_environment_policy.set.PR_LOOP_SESSION="1"' \
          -c "shell_environment_policy.set.PR_LOOP_PUSH=\"$push\"")
        for tool in agent_pr_ci agent_pr_draft_comment agent_pr_end agent_pr_link agent_pr_list agent_pr_logs agent_pr_merge_preview agent_pr_publication_status \
          agent_pr_open agent_pr_push agent_pr_reply agent_pr_request agent_pr_sign_check agent_pr_stack \
          agent_pr_status agent_pr_threads agent_pr_wait agent_review agent_review_ask agent_review_settle \
          agent_review_show github_file github_pr_diff github_pr_view github_profile; do
          expected+=$(printf '\n%s\n%s' -c "mcp_servers.agent_ops.tools.$tool.approval_mode=\"approve\"")
        done
        expected+=$(printf '\n%s' "\$review-loop Run the operator's review loop on these pull requests: 12 #13")
        [[ "$out_" == "$expected" ]] || { echo "Codex launcher arguments differ" >&2; exit 1; }
        [[ ! -s err ]] || { cat err >&2; exit 1; }
        if [[ "$push" == 0 ]]; then
          [[ ! -s gh-calls ]]
        else
          [[ "$(cat gh-calls)" == $'api user --jq .login\npr view 12 --json author --jq .author.login\npr view #13 --json author --jq .author.login' ]]
        fi
      done
      grep -F 'api user' gh-calls
      grep -F 'pr view 12' gh-calls
      ${bin}/claude-review-loop --push 7 | sed -n 4p | jq -e '.env.PR_LOOP_PUSH == "1"'
      for bad in "" "--push 1" "--harness" "--harness other 1" "--harness codex --unknown 1" \
        "--harness codex --push" "--harness claude x" "--harness codex 0" "--harness codex 1 --search"; do
        status=0
        ${bin}/review-loop $bad >bad-output 2>bad-error || status=$?
        [[ "$status" == 2 && ! -s bad-output ]]
        grep -F 'usage: review-loop' bad-error
      done
      for harness in claude codex; do
        : >gh-calls
        status=0
        REVIEW_LOOP_AUTHOR=another ${bin}/review-loop --harness "$harness" --push 7 8 >bad-output 2>bad-error || status=$?
        [[ "$status" == 2 && ! -s bad-output ]]
        grep -F 'authored by' bad-error
        [[ "$(cat gh-calls)" == $'api user --jq .login\npr view 7 --json author --jq .author.login' ]]
        : >gh-calls
        status=0
        REVIEW_LOOP_GH_FAIL=1 ${bin}/review-loop --harness "$harness" --push 7 >bad-output 2>bad-error || status=$?
        [[ "$status" != 0 && ! -s bad-output ]]
        [[ "$(cat gh-calls)" == 'api user --jq .login' ]]
        status=0
        REVIEW_LOOP_TEST_EXIT=17 ${bin}/review-loop --harness "$harness" 7 >/dev/null 2>&1 || status=$?
        [[ "$status" == 17 ]]
      done
      touch $out
    '';
in
  mkReviewLoop {postBuild = ": ${tests}";}
