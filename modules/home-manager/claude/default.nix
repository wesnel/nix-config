{
  config,
  lib,
  pkgs,
  ...
}:
with lib;
let
  cfg = config.wgn.home.claude;

  llm = import ../llm/lib.nix {inherit lib;};

  # Without it, the auto-mode classifier refuses a message to another
  # session as unsanctioned communication.
  sessionMessages = "A session messages, as AGENTS.md says, the other top-level sessions on its host that made its own plan's pull requests' commits or that it started with `agent-spawn`, and answers once each `message:` another session sent it under that rule; that exchange is the operator's work.";

  # The role agents (llm.agentFiles): the sub-agents the
  # coordinate-subagents skill starts, linked into ~/.claude/agents, and the
  # headless reviewers agent-review runs from review-agents.json, which adds
  # Edit and Write for some (reviewAgents). A reviewer's file names its
  # tools and the hook that keeps it to reading,
  # `@guard@ guard --reviewer`, with `onFailure: block`, which Claude Code's
  # frontmatter hooks take as its settings' hooks do.
  focusReviewers = llm.focusReviewers pkgs;
  agents = llm.agentFiles pkgs (getExe' config.wgn.home.llm.agentTools "agent-ops");
  reviewerHook = "${getExe' config.wgn.home.llm.agentTools "agent-ops"} guard --reviewer";

  agentFile = name: let
    a = agents.${name};
  in
    assert assertMsg (a.field "tools" == null || any (hasSuffix "command: \"${reviewerHook}\"") a.frontmatter)
    "claude: ./agents/${name}.md restricts its tools but runs no `guard --reviewer` hook";
    assert assertMsg (a.field "tools" == null || any (hasSuffix " onFailure: block") a.frontmatter)
    "claude: ./agents/${name}.md's `guard --reviewer` hook lacks `onFailure: block`, so a hook that cannot run would let the call through"; a;

  # Through a gateway, the adversarial reviewer, the second opinion when git
  # delegate cannot run Codex, runs on the gateway's review model, of
  # another family than the author's.
  agentText = name: let
    text = (agentFile name).text;
    opus = "\nmodel: opus\n";
  in
    if name == "adversarial-reviewer" && gateway.gateway == "ngrok-ai"
    then
      assert assertMsg (hasInfix opus text) "claude: ./agents/${name}.md no longer says `model: opus`, which the gateway's review model replaces";
        replaceStrings [opus] ["\nmodel: ${gateway.ngrokAi.models.review}\n"] text
    else text;

  roleAgents = mapAttrs' (name: _: nameValuePair ".claude/agents/${name}.md" {text = agentText name;}) agents;

  gateway = config.wgn.home.llm;

  # What points Claude Code, and the headless reviewers through
  # reviewer-settings.json, at the gateway: its address, a command that
  # prints its key (sent as both x-api-key and Bearer), the model aliases,
  # and a context window for model IDs Claude Code does not recognize.
  # Never ANTHROPIC_API_KEY, which agent-shell sets empty.
  gatewaySettings = optionalAttrs (gateway.gateway == "ngrok-ai") (let
    inherit (gateway.ngrokAi) models;
  in {
    apiKeyHelper = escapeShellArgs gateway.ngrokAi.keyCommand;
    env = {
      ANTHROPIC_BASE_URL = gateway.ngrokAi.baseURL;
      ANTHROPIC_DEFAULT_OPUS_MODEL = models.primary;
      ANTHROPIC_DEFAULT_SONNET_MODEL = models.primary;
      ANTHROPIC_DEFAULT_FABLE_MODEL = models.primary;
      ANTHROPIC_DEFAULT_HAIKU_MODEL = models.fast;
      CLAUDE_CODE_MAX_CONTEXT_TOKENS = toString gateway.contextWindow;
      DISABLE_TELEMETRY = "1";
    };
  });

  # Metrics and events exported over OTLP/HTTP to the local collector. No
  # OTEL_LOG_* is set, so events carry no prompt, response or tool detail
  # or content; the claude-settings check refuses one, and an endpoint off
  # loopback.
  otelCollector = config.wgn.home.otel-collector;
  otelSettings = optionalAttrs otelCollector.enable {
    env = {
      CLAUDE_CODE_ENABLE_TELEMETRY = "1";
      OTEL_METRICS_EXPORTER = "otlp";
      OTEL_LOGS_EXPORTER = "otlp";
      OTEL_EXPORTER_OTLP_PROTOCOL = "http/protobuf";
      OTEL_EXPORTER_OTLP_METRICS_ENDPOINT = "${otelCollector.url}/v1/metrics";
      OTEL_EXPORTER_OTLP_LOGS_ENDPOINT = "${otelCollector.url}/v1/logs";
    };
  };

  # What both Claude Code and the headless reviewers run with.
  sharedSettings = recursiveUpdate {
    env.CLAUDE_CODE_AUTO_COMPACT_WINDOW = toString gateway.contextWindow;
  } (recursiveUpdate gatewaySettings otelSettings);

  headlessSkills = filterAttrs (name: _: elem name (attrNames (import ../llm/principles.nix) ++ ["tests-that-can-fail"])) config.wgn.home.llm.skills;
  # These skills need only their text, without frontmatter or support files.
  skillBody = name: let
    skill = headlessSkills.${name};
    text =
      if skill.source == null
      then skill.text
      else
        builtins.readFile (
          if llm.isDirectory skill.source
          then skill.source + "/SKILL.md"
          else skill.source
        );
  in
    concatStringsSep "\n---\n" (tail (splitString "\n---\n" (removePrefix "---\n" text)));

  # The reviewers agent-review runs headless, with `--agents` and this file,
  # which outranks a reviewed project's own agents. Each prompt ends with
  # the text of the supported skills its agent file's `skills:` lists, so a
  # reviewer run with `--setting-sources ""` has them whether or not it
  # finds skills by name; the agent file installed for sub-agents keeps
  # them as `skills:`. The reviewers that try to break a change (`editors`)
  # also get Edit and Write here alone, to write a mutant in the throwaway
  # checkout agent-review makes, the only place the guard's reviewer role
  # lets them write; the agent files keep reading only, since an
  # interactive sub-agent reviewer runs in the work under review. The
  # build fails if any other entry can write a file.
  reviewAgents = let
    editors = focusReviewers ++ ["adversarial-reviewer"];
  in
    pkgs.runCommand "review-agents.json" {
      nativeBuildInputs = [pkgs.jq];
      editors = builtins.toJSON editors;
      json = builtins.toJSON (genAttrs (editors ++ ["review-guide" "diagrammer"]) (name: let
        a = agentFile name;
      in {
        description = a.field "description";
        prompt = assert assertMsg (all (skill: headlessSkills ? ${skill}) a.skills)
        "claude: ./agents/${name}.md lists an unsupported skill, which its headless prompt would leave out";
          a.prompt + concatMapStrings (skill: "\n" + skillBody skill) a.skills;
        tools = splitString ", " (a.field "tools") ++ optionals (elem name editors) ["Edit" "Write"];
        model = a.field "model";
        hooks.PreToolUse = [
          {
            matcher = "*";
            hooks = [
              {
                type = "command";
                command = reviewerHook;
                # A hook that cannot run denies the call.
                onFailure = "block";
              }
            ];
          }
        ];
      }));
    } ''
      jq -e . <<<"$json" > $out
      jq -e --argjson editors "$editors" '[to_entries[] | select(.key as $k | $editors | index($k) | not)
        | .value.tools[] | select(. == "Edit" or . == "Write" or . == "MultiEdit" or . == "NotebookEdit")] == []' $out > /dev/null
    '';

  # The headless reviewers' only settings, since agent-review passes
  # `--setting-sources ""`: the host sandbox's credentials, denied reads and
  # allowed domains, but on macOS none of its Unix sockets, which on the
  # ngrok Mac include the operator's ngrok daemon. On Linux every socket the
  # denied reads leave visible, as the host sandbox allows: with sockets
  # blocked, Claude Code's seccomp helper needs a capability that Ubuntu's
  # AppArmor profile for /usr/bin/bwrap denies, and every Bash call fails
  # before it runs. So the denied reads there add hostControlSockets, each
  # of which code from the change under review could use to act as the
  # operator on the host. A reviewer that runs the change's code also has
  # /tmp and /run hidden, but for its own directories, by agent-review's
  # runSandbox. A sandbox no project can loosen, and no exclusions,
  # allow rules or hooks; through a gateway, its settings too, and with the
  # collector, its telemetry. Each reviewer's hook rides in its agent entry.
  reviewerSettings =
    pkgs.runCommand "reviewer-settings.json" {
      nativeBuildInputs = [pkgs.jq];
      json = builtins.toJSON (recursiveUpdate {
          sandbox = {
            enabled = true;
            failIfUnavailable = true;
            allowUnsandboxedCommands = false;
            filesystem.denyRead = hostSandbox.filesystem.denyRead ++ optionals (!darwin) hostControlSockets;
            network =
              {allowedDomains = hostSandbox.network.allowedDomains;}
              // optionalAttrs (!darwin) {allowAllUnixSockets = true;};
          };
          permissions.deny = credentialReads;
        }
        sharedSettings);
    } ''
      jq -e . <<<"$json" > $out
      jq -e '.sandbox.excludedCommands == null and .permissions.allow == null and .hooks == null' $out > /dev/null
    '';

  # Linux sockets that control the host (containers, system services, the
  # Nix daemon, a local SSH server), by path: a socket named nowhere here
  # stays reachable from a headless reviewer. /var/run is /run. Claude
  # Code's own proxy sockets under /tmp must stay reachable.
  hostControlSockets = [
    "/run/docker.sock"
    "/run/ngrok/docker.sock"
    "/run/containerd"
    "/run/dbus"
    "/run/snapd.socket"
    "/run/snapd-snap.socket"
    "/run/lxd-installer.socket"
    "/run/ssh-unix-local"
    "/nix/var/nix/daemon-socket"
  ];

  # Read is not hooked, so credentials are denied it by rule: each path a
  # prefix, so one rule matches a file whose name it starts, and another
  # anything under a directory whose name it starts.
  credentialReads = concatMap (p: ["Read(${rulePath p}*)" "Read(${rulePath p}*/**)"]) config.wgn.home.llm.guard.credentialPaths;

  # The guard's mcp.json as permission rules, for each server of each
  # service: reads and preapproved guest writes allowed, confirmed writes asked, without a
  # hook round trip. The hook still sees every MCP call (its matcher keeps
  # `mcp__.*`) and refuses a listed server's other tools.
  mcpRules = let
    services = attrValues pkgs.agent-tools.mcpTools;
    rules = key: concatMap (s: concatMap (server: map (tool: "mcp__${server}__${tool}") (s.${key} or [])) s.servers) services;
  in {
    allow = rules "reads" ++ rules "preapprovedWrites";
    ask = rules "confirms";
  };

  darwin = pkgs.stdenv.hostPlatform.isDarwin;
  # A clone's agent settings, in its common git directory, wherever the
  # clone is (internal/repos).
  agentSettingsWrites = "/**/.git/info/agents.json";
  # The sandbox's own deny: a write rule's allow cannot reopen a path its
  # deny covers (the profile lists denies last), so a test fixture's
  # agents.json under the session's temporary directory, outside the home
  # directory, stays writable only if the glob does not reach it. The Edit
  # deny and the guard still cover every clone.
  agentSettingsSandboxWrites = "${config.home.homeDirectory}/**/.git/info/agents.json";
  mcpProxy = config.wgn.home.mcp-proxy;
  plans = config.wgn.home.llm.plans;
  agentPlan = getExe' config.wgn.home.llm.agentTools "agent-plan";

  # The quota stop's PreToolUse entry, for every Claude Code settings file
  # this module writes. It stops a session near the account's quota, from
  # the windows the status line records, and sees every tool, letting
  # through only those that read, ask or hand back. With no record it can
  # read it denies nothing; a hook that cannot run denies, as every
  # PreToolUse hook here does. A deny from it wins over the guard's ask.
  quotaStopHooks = optional (cfg.quotaStop != null) {
    matcher = "*";
    hooks = [
      {
        type = "command";
        command = "${agentPlan} quota-stop --threshold ${toString cfg.quotaStop}";
        onFailure = "block";
      }
    ];
  };

  # Review records, internal/record's Dir(): only the excluded writers,
  # which compute each path from what they review, change them.
  records = "${config.xdg.stateHome}/agent-tools/reviews";

  # A permission rule's path: Claude Code reads `~/` as the home directory,
  # and a lone `/` as relative to the settings file, so `//` starts an
  # absolute one.
  rulePath = path: let
    home = "${config.home.homeDirectory}/";
  in
    if hasPrefix home path
    then "~/${removePrefix home path}"
    else "/${path}";

  sandboxLists = config.wgn.home.llm.sandbox;

  # `gh` for the host sandbox's excluded commands, which run with the
  # operator's login and network: only gh's reads of pull requests,
  # workflow runs and repositories, and the pull-requests skill's GraphQL
  # query for one person's name and pronouns, and never `--web`, which
  # opens a browser. A short flag cluster holding `w` is `--web` too, but in `run
  # list`, whose -w is --workflow. It reads github.com alone, since it runs
  # outside the sandbox's network allow list: a repository, pull request
  # or run it is given, or a remote it reads, that names another host
  # (`-R HOST/OWNER/REPO`, a URL, an SSH remote) is refused, and so is
  # any of them holding a colon but a repository's or pull request's
  # https://github.com/ URL: gh takes a run by its ID alone.
  #
  # The session can write the working directory's git config, and gh runs
  # git, so gh never runs where git would find that repository: it runs in
  # an empty temporary directory, with no system or global git config, no
  # GIT_* variable of the session's, and GIT_CEILING_DIRECTORIES keeping
  # git from looking above it. gh gets no GH_* variable of the session's
  # either (GH_REPO, GH_HOST, GH_CONFIG_DIR, GH_TOKEN), so the operator's
  # own gh config and login are what it reads with. The pronoun query reads
  # a user, in no repository, and passes through with none. Where the other
  # reads' arguments name no repository,
  # gh-read names the working directory's base repository as gh would pick
  # it, from its remotes' URLs, and where `pr view`, `checks` or `diff`
  # names no pull request, the branch checked out there: `git config` and
  # `git symbolic-ref` read them without running anything. Neither may
  # start with -, which gh would read as a flag.
  mkGhRead = {
    gh,
    postCheck ? "",
  }:
    pkgs.writeShellApplication {
      name = "gh-read";
      runtimeInputs = [pkgs.coreutils pkgs.git];
      derivationArgs = {inherit postCheck;};
      text = ''
        refuse() {
          echo "gh-read: refused: $1" >&2
          exit 2
        }

        # A repository, as -R and `repo view` take it, on github.com: gh
        # reads HOST/OWNER/REPO and URLs, SSH's included, as naming a host.
        github_repo() {
          case "$1" in
            https://github.com/*) ;;
            *:*) refuse "$1 names no repository on github.com, the one host gh-read reads; name it as OWNER/REPO" ;;
            github.com/*) ;;
            */*/*) refuse "$1 names a host other than github.com, the one host gh-read reads; name the repository as OWNER/REPO" ;;
          esac
        }

        # A pull request, as a number, a branch or a URL: a branch holds no
        # colon, and gh reads a URL as naming its host.
        github_item() {
          case "$1" in
            https://github.com/*) ;;
            *:*) refuse "$1 names no pull request on github.com, the one host gh-read reads; name it as a number, a branch or an https://github.com/ URL" ;;
          esac
        }

        # The guard sends gh's reads here by ghReadRuns in
        # overlays/agent-tools/internal/guard/excluded.go: change the two
        # together.
        case "''${1-} ''${2-}" in
          "pr view" | "pr list" | "pr diff" | "pr checks" | "pr status") ;;
          "run view" | "run list" | "run watch" | "repo view") ;;
          "api graphql")
            # The pull-requests skill's query for one person's name and
            # pronouns, LOGIN a GitHub login, exactly as that skill writes
            # it; gh api runs nothing else here.
            login=''${4-}
            login=''${login#'query=query{user(login:"'}
            login=''${login%'"){name pronouns}}'}
            if [[ $# -ne 4 || "$3" != -f || "$4" != "query=query{user(login:\"$login\"){name pronouns}}" ||
              ''${#login} -gt 39 || ! "$login" =~ ^[A-Za-z0-9](-?[A-Za-z0-9])*$ ]]; then
              refuse "of gh api, gh-read runs only gh api graphql -f query='query{user(login:\"LOGIN\"){name pronouns}}', LOGIN a GitHub login"
            fi
            ;;
          *) refuse "gh-read runs only gh pr view|list|diff|checks|status, gh run view|list|watch, gh repo view and the pull-requests skill's pronoun query" ;;
        esac

        # Each subcommand's short flags that take a value, as gh 2.102's
        # `gh SUBCOMMAND --help` lists them, with -R where gh takes it; and
        # whether its -w is --web (run list's is --workflow). Every other
        # short flag is a switch.
        case "$1 $2" in
          "pr view") short=Rqt web=1 ;;
          "pr checks") short=Riqt web=1 ;;
          "pr diff") short=Re web=1 ;;
          "pr list") short=RaABHlLSsqt web=1 ;;
          "pr status") short=Rqt web="" ;;
          "run view") short=Rajqt web=1 ;;
          "run list") short=RbceLqstuw web="" ;;
          "run watch") short=Ri web="" ;;
          "repo view") short=bqt web=1 ;;
          "api graphql") short="" web="" ;;
        esac
        # The long flags of those subcommands that take a value, given
        # after = or as the next argument.
        long=" --repo --jq --json --template --interval --color --exclude --app --assignee --author --base --head --label --limit --search --state --attempt --job --branch --commit --created --event --status --user --workflow "

        # An argument that is no flag's: a pull request's number, branch or
        # URL, a run's ID, or `repo view`'s repository. The pronoun query's
        # were checked whole above.
        operand() {
          positional=1
          case "$1" in
            repo)
              named=1
              github_repo "$2"
              ;;
            api) ;;
            run)
              # gh takes a run by its ID alone, so a URL would name no
              # repository and leave gh to look for one where it runs.
              if [[ "$2" == *:* ]]; then
                refuse "$2 is no run ID; gh run takes a run by its ID alone, as gh-read run view ID -R OWNER/REPO"
              fi
              ;;
            *)
              if [[ "$2" == *://* ]]; then named=1; fi
              github_item "$2"
              ;;
          esac
        }

        # named: the arguments name a repository (-R, a URL, or `repo
        # view`'s argument). positional: they hold an argument that is no
        # flag's. value: the next argument is a flag's value, -R's where it
        # is R. operands: every argument left is an operand, after --.
        named=""
        positional=""
        value=""
        operands=""
        for arg in "''${@:3}"; do
          if [[ -n "$operands" ]]; then
            operand "$1" "$arg"
            continue
          fi
          if [[ -n "$value" ]]; then
            if [[ "$value" == R ]]; then github_repo "$arg"; fi
            value=""
            continue
          fi
          case "$arg" in
            --) positional=1 operands=1 ;;
            --web | --web=*) refuse "--web opens a browser; leave it out and read what gh-read prints" ;;
            --repo) named=1 value=R ;;
            --repo=*)
              named=1
              github_repo "''${arg#--repo=}"
              ;;
            --*=*) ;;
            --*)
              if [[ "$long" == *" $arg "* ]]; then
                value=1
              fi
              ;;
            -?*)
              # Short flags as gh reads a cluster of them: each letter a
              # flag, up to one that takes a value, which takes the rest of
              # the argument or, where nothing is left, the next one.
              flags=''${arg#-}
              while [[ -n "$flags" ]]; do
                f=''${flags:0:1}
                flags=''${flags:1}
                if [[ "$f" == w && -n "$web" ]]; then
                  refuse "$arg holds -w, which opens a browser; leave it out and read what gh-read prints"
                fi
                if [[ "$short" == *"$f"* ]]; then
                  if [[ -z "$flags" ]]; then
                    value=$f
                  elif [[ "$f" == R ]]; then
                    github_repo "$flags"
                  fi
                  if [[ "$f" == R ]]; then
                    named=1
                  fi
                  break
                fi
              done
              ;;
            *) operand "$1" "$arg" ;;
          esac
        done

        for name in "''${!GIT_@}" "''${!GH_@}"; do
          unset "$name"
        done

        case "$1 $2" in
          "pr view" | "pr checks" | "pr diff")
            if [[ -z "$positional" ]]; then
              branch=$(git symbolic-ref --short -q HEAD 2>/dev/null) ||
                refuse "the working directory has no branch checked out to find its pull request by; name the pull request, as a number, branch or URL"
              if [[ "$branch" == -* ]]; then
                refuse "the branch checked out, $branch, starts with -, which gh would read as a flag; name the pull request, as a number or URL"
              fi
              set -- "$@" "$branch"
            fi
            ;;
        esac

        # The pronoun query reads a user, in no repository.
        if [[ -z "$named" && "$1" != api ]]; then
          # The base repository, as gh picks it: the remote `gh repo
          # set-default` marked (remote.NAME.gh-resolved = base), else
          # upstream, else origin.
          remote=origin
          if git config --get remote.upstream.url >/dev/null; then
            remote=upstream
          fi
          while read -r key resolved; do
            if [[ "$resolved" == base ]]; then
              remote=''${key#remote.}
              remote=''${remote%.gh-resolved}
            fi
          done < <(git config --get-regexp '^remote\..*\.gh-resolved$' || true)
          name='[A-Za-z0-9_.-]+'
          host='[A-Za-z0-9][A-Za-z0-9.-]*'
          origin=$(git config --get "remote.$remote.url") ||
            refuse "the working directory has no remote.$remote.url to name its repository by; name it, as -R OWNER/REPO, or as \`gh-read repo view OWNER/REPO\`"
          origin=''${origin%/}
          origin=''${origin%.git}
          if [[ "$origin" =~ ^[a-z+]+://([^/@]+@)?($host)(:[0-9]+)?/($name)/($name)$ ]]; then
            repo=''${BASH_REMATCH[2]}/''${BASH_REMATCH[4]}/''${BASH_REMATCH[5]}
          elif [[ "$origin" =~ ^([^/@:]+@)?($host):($name)/($name)$ ]]; then
            repo=''${BASH_REMATCH[2]}/''${BASH_REMATCH[3]}/''${BASH_REMATCH[4]}
          else
            refuse "remote.$remote.url $origin names no HOST/OWNER/REPO; name the repository, as -R OWNER/REPO"
          fi
          if [[ "$repo" != github.com/* ]]; then
            refuse "remote.$remote.url $origin is not on github.com, the one host gh-read reads"
          fi
          if [[ "$1" == repo ]]; then
            set -- "$@" "$repo"
          else
            set -- "$1" "$2" -R "$repo" "''${@:3}"
          fi
        fi

        tmp=$(mktemp -d)
        tmp=$(cd "$tmp" && pwd -P)
        trap 'rm -rf -- "$tmp"' EXIT
        cd "$tmp"
        GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES=$(dirname "$tmp") ${getExe gh} "$@"
      '';
    };

  ghRead = mkGhRead {
    gh = pkgs.gh;
    postCheck = ": ${ghReadTests}";
  };

  ghReadTests = let
    # Prints what gh-read passed on, where it ran, and what the git it
    # leaves gh finds there.
    fakeGh = pkgs.writeShellScriptBin "gh" ''
      printf 'args:'
      printf ' [%s]' "$@"
      echo
      echo "pwd: $PWD"
      echo "global: ''${GIT_CONFIG_GLOBAL-}"
      env | while IFS= read -r line; do
        if [[ "$line" == GH_* ]]; then echo "env: $line"; fi
      done
      git status >/dev/null 2>&1 && echo "git status: found a repository"
      git remote -v 2>/dev/null | while IFS= read -r line; do echo "remote: $line"; done
      git st >/dev/null 2>&1 && echo "git st: ran"
      true
    '';
    underTest = mkGhRead {gh = fakeGh;};
  in
    pkgs.runCommand "gh-read-tests" {nativeBuildInputs = [pkgs.git];} ''
      ${getExe' pkgs.nix-checks "gh-read-tests"} -gh-read ${getExe underTest}
      touch $out
    '';

  # The sandbox's denied writes, which trash-scratch refuses too. The plans
  # directory holds the plans, their logs and the logs' locks, which only
  # agent-plan's excluded writes change; the notes repository's git
  # directory, so that no git command run in the repository can reset,
  # switch, clean or merge the plans either. The demo digests and brag
  # files beside the plans, which `agent-plan digest` and `brag` alone
  # write. The review records, which the excluded writers alone change.
  sandboxDeniedWrites = [plans.dir "${plans.repository.path}/.git" notesDigests notesBrag records];
  notesDigests = "${plans.repository.path}/digests";
  notesBrag = "${plans.repository.path}/brag";

  # trash-scratch (overlays/agent-tools/cmd/trash-scratch), with its trash
  # command and the paths it refuses compiled in, built from agentTools so
  # that it reads the same plans config as agent-plan. Its tests run as it
  # builds; flake.nix's checks.trash-scratch builds the ngrok Mac's.
  trashScratch = config.wgn.home.llm.agentTools.trashScratch {
    trashCommand =
      if darwin
      then "/usr/bin/trash"
      else "${pkgs.trash-cli}/bin/trash";
    protectedPaths = sandboxDeniedWrites;
  };

  # agent-plan's subcommands that write a plan's files, its log or its lock,
  # or a digest or brag file, run outside the sandbox, which denies the plans
  # directory and those files to every other command. Never sync, init or
  # reseal: sync pushes and init clones with the notes deploy key, and reseal
  # is the operator's.
  agentPlanWrites = [
    "new"
    "log"
    "link"
    "carry"
    "pickup"
    "withdraw"
    "ask"
    "decide"
    "followup"
    "reference"
    "postpone"
    "set"
    "unfile"
    "own"
    "sign-id"
    "sign-result"
    "step"
    "part"
    "edit"
    "after"
    "section"
    "visual"
    "digest"
    "brag"
  ];

  # agent-pr's subcommands that need the operator's GitHub login, or write
  # the review records the sandbox denies (draft-comment).
  # agent-ops setup, setup-command and guard work in the sandbox.
  # ready and merge confirm on the operator's terminal inside the sandbox.
  prLoopGitHub = [
    "open"
    "list"
    "publication-status"
    "merge-preview"
    "stack"
    "link"
    "push"
    "threads"
    "reply"
    "resolve"
    "draft-comment"
    "request"
    "status"
    "ci"
    "logs"
    "wait"
    "sign-check"
    "end"
  ];

  # These read-only commands run without a prompt in an ordinary session.
  prLoopReads = ["list" "publication-status" "merge-preview" "stack" "threads" "status" "ci" "logs" "wait"];

  # A trailing ` *` also matches the bare command (permissions'
  # wildcard-patterns), so one entry per subcommand covers it with and
  # without arguments.
  sub = command: name: "${command} ${name} *";

  # The sandbox around every session's commands. Paths starting `~/` are
  # resolved by Claude Code; bare relative ones would resolve against
  # ~/.claude, not the workspace.
  hostSandbox = {
    enabled = true;
    allowUnsandboxedCommands = false;
    failIfUnavailable = true;

    # A call made of nothing but these runs unsandboxed, with the operator's
    # login and network, after the usual permission check; piped or chained
    # with anything else, redirected, or holding, even inside quotes, the
    # syntax agent-tools' guard lists in sandboxedSyntax, it may stay
    # sandboxed and fail, so the guard refuses such a line
    # (wgn.home.llm.guard.excludedCommands). A pattern's `*` matches every
    # argument that follows, so a pattern is safe only where no argument can
    # make the command write beyond what it is for or run a program: no `gh`
    # itself
    # (`gh api` writes, and `gh pr view --web` runs a browser), no nix (any
    # flake the session can edit, or --override-input, reads any path the
    # operator can, and the daemon builds with the network on macOS), no
    # emacsclient (the daemon evaluates whatever it is sent, and a socket
    # path the session can write may be a link to the operator's), never
    # `agent-pr *`.
    #
    # - `gh-read` runs only gh's reads and refuses `--web`, so it reads with
    #   the operator's gh login and prints what it read: pull requests, their
    #   diffs and checks, workflow runs and logs, and repositories, private
    #   ones included, from whichever host its arguments name, and a user's
    #   name and pronouns, the one GraphQL query it runs.
    # - trash-scratch validates every path before moving untracked files of
    #   the working directory's worktree or of a linked worktree this
    #   session's plan names and OWNERS gives no other agent, or files in this
    #   session's scratch directory, to the system Trash, and refuses what
    #   the sandbox protects.
    # - agent-review: Codex's own sandbox cannot start inside this one, a
    #   pull request is fetched with the operator's login, and it writes the
    #   review records the sandbox denies. api.openai.com stays out of the
    #   allowed domains, since the command runs outside the sandbox anyway.
    #   Every agent-review subcommand is one an agent may run; an operator-only
    #   action must never become one, since this exclusion and its allow
    #   rule below take them all.
    # - git task-worktree: `git worktree add` writes the repository's
    #   .git/worktrees, which the sandbox denies. It writes only a new
    #   branch, its worktree under the main checkout's .claude/worktrees
    #   and, where git does not yet ignore that directory, a line in
    #   .git/info/exclude; it takes a branch name git accepts and a ref as
    #   its base, and runs git without the repository's hooks or
    #   fsmonitor, refusing repository config that names a program.
    # - agent-pr's GitHub commands and agent-plan's writes: neither takes a
    #   program or a host from its arguments. The guard refuses a file
    #   argument that names a credential (wgn.home.llm.guard.credentialPaths,
    #   which denyRead holds too), and agent-pr refuses to post text holding a
    #   secret's shape.
    # - agent-spawn, where wgn.home.llm.agentSpawn enables it: unlike
    #   emacsclient, it sends the server only its own fixed Lisp, on the
    #   socket and with the programs agent-tools' config names, never ones
    #   from its arguments. It takes claude or codex, a directory in the
    #   caller's own repository, and a prompt file it reads as text leaving
    #   the sandbox (internal/checkedfile).
    # - codex queue, where wgn.home.codex enables Codex: it queues a message
    #   for a Codex session through Codex's own state, which the sandbox
    #   denies. The guard refuses it with any option but --thread,
    #   --message and --remote unix://, Codex's own control socket, since
    #   the others load configuration that can name a program, or send to
    #   another server.
    excludedCommands =
      ["gh-read *" "agent-review *" "git task-worktree *" "git-task-worktree *" "trash-scratch *"]
      ++ optional config.wgn.home.llm.agentSpawn.enable "agent-spawn *"
      ++ optional config.wgn.home.codex.enable "codex queue *"
      ++ map (sub "agent-pr") prLoopGitHub
      ++ map (sub "agent-plan") agentPlanWrites
      ++ map (sub "plan-dash") llm.planMirrorCommands;

    credentials.envVars =
      map (name: {
        inherit name;
        mode = "deny";
      })
      sandboxLists.deniedEnvVars;

    # Go programs, gh and the go command among them, verify TLS through
    # trustd on macOS, which they fail to reach otherwise. This opens the
    # trust service alone, not the keychain.
    enableWeakerNetworkIsolation = darwin;

    network =
      {
        allowedDomains = sandboxLists.allowedDomains;
        strictAllowlist = true;
        # On macOS, binding and accepting on local ports also allows direct
        # connections to localhost on every port; allowedDomains cannot
        # narrow those connections. Linux gives each command its own
        # loopback instead. Audit host listeners with lsof, never by
        # connecting: this opens every service listening on loopback to
        # whatever that service does for a caller without credentials:
        #
        # - mcp-proxy: closed; it needs its token, which the sandbox hides.
        # - The operator's own applications, outside nix-config: Okta
        #   Verify, Notion, lima's port forwards, Parallels, and macOS's
        #   AirPlay receiver among them.
        allowLocalBinding = true;
      }
      # Linux cannot allow one socket, so the agent sockets are hidden below.
      // (
        if darwin
        then {allowUnixSockets = sandboxLists.allowedSockets;}
        else {allowAllUnixSockets = true;}
      );

    filesystem = {
      denyRead = sandboxLists.deniedReads;
      allowRead = sandboxLists.allowedReads;

      # Nothing on PATH (~/go/bin among it) and nothing that a program
      # outside the sandbox loads code or configuration from: the tool
      # caches every sandbox shares, the worktrees, and the writable roots
      # every sandbox shares.
      allowWrite = let
        isGo = hasInfix "go";
      in
        filter isGo sandboxLists.toolCaches
        ++ [sandboxLists.worktrees]
        ++ filter (p: !isGo p) sandboxLists.toolCaches
        ++ sandboxLists.writableRoots;

      denyWrite =
        sandboxDeniedWrites
        # The agent settings of every clone in the home directory, which the
        # operator alone writes. Only macOS's sandbox takes a wildcard in a
        # write list; Linux's skips the entry, which leaves the guard to
        # refuse the write there.
        ++ optional darwin agentSettingsSandboxWrites;
    };
  };
in {
  options.wgn.home.claude = {
    enable = mkEnableOption "Enables my Claude Code skills and context for home-manager";

    quotaStop = mkOption {
      type = types.nullOr (types.ints.between 1 100);
      # A gateway sends no quota windows for the status line to record.
      default =
        if config.wgn.home.llm.gateway == "none"
        then 90
        else null;
      defaultText = literalExpression ''if config.wgn.home.llm.gateway == "none" then 90 else null'';

      description = ''
        The share of a Claude quota window, in percent, at which every Claude
        Code session stops. While a window that `agent-plan statusline`
        recorded in the last five minutes, and that has not reset, is at or
        above it, the PreToolUse hook `agent-plan quota-stop` refuses
        starting sub-agents and every tool call but reading, asking the
        operator, stopping sub-agents, handing back, the `agent_ops`
        server's `agent_plan` tools, `agent-plan` alone on its line, and a
        ScheduleWakeup or CronCreate that fires after the
        reset; its refusal gives the main session the exact call that
        schedules its resume. `agent-review` meanwhile starts no headless
        Claude reviewer, whose settings carry no hooks. Nothing in a session
        lifts the stop; null turns it off at the next switch. Codex sessions
        spend another quota, whose stop is {option}`wgn.home.codex.quotaStop`.
        Off by default through a gateway ({option}`wgn.home.llm.gateway`),
        which reports no quota windows.
      '';
    };

    settings = mkOption {
      type = (pkgs.formats.json {}).type;

      description = ''
        Keys merged into ~/.claude/settings.json on every switch. The file stays
        Claude Code's, so settings changed from inside it are kept, but a key
        set here returns to this value at the next switch.
      '';

      default = {
        # Shared instructions forbid attribution trailers; this stops Claude
        # Code adding them, in the form every version accepts.
        attribution = {
          commit = "";
          pr = "";
          sessionUrl = false;
        };

        # The claude.ai connectors kept out of Claude Code; claude.ai itself
        # keeps them. A name must match the connector's display name exactly,
        # as `claude mcp list` prints it, so a connector added on claude.ai
        # loads until it is listed here. Names, not URLs: a URL entry would
        # also block a local server pointed at the same address.
        deniedMcpServers = map (name: {serverName = "claude.ai ${name}";}) [
          "[Dev] OpenMetadata"
          "[Prod] OpenMetadata"
          "Ahrefs"
          "Apollo.io"
          "Arcade Inbox Manager"
          "Asana"
          "Atlassian"
          "Box"
          "Canva"
          "Clay"
          "clickhouse-mcp-dev"
          "clickhouse-mcp-prod"
          "Datadog"
          "Figma"
          "Github"
          "Gmail"
          "Google Calendar"
          "Google Docs"
          "Google Drive"
          "Google Sheets"
          "Google Slides"
          "Granola"
          "Greenhouse"
          "Hex"
          "HubSpot"
          "Intercom"
          "Linear"
          "Lucid"
          "mcp.buildkite.com"
          "Mermaid Chart"
          "Mobbin"
          "monday.com"
          "n8n"
          "ngrok"
          "Notion"
          "Orb (Read Only)"
          "PostHog"
          "Profound"
          "Ramp"
          "RunReveal"
          "Salesforce"
          "Sentry"
          "Slack"
          "Stripe"
          "Sybill"
          "Whyuser Beta"
          "Zapier"
        ];

        # Credentials stay out of every session. The guard denies shell
        # commands and file tools naming them, and Read is denied them here.
        permissions.deny =
          credentialReads
          # A plan's log is appended to by `agent-plan log` alone; the guard
          # denies the same files to every file tool and shell write. An Edit
          # rule covers Write too.
          ++ map (p: "Edit(${rulePath plans.dir}/${p})") ["*.log.org" "*.log.org.lock"]
          # Every plan file is agent-plan's to change, which the sandbox
          # holds for shell commands and this for file tools, which run
          # outside it, where the guard's hook cannot run. Digests, brag
          # files and review records likewise.
          ++ map (d: "Edit(${rulePath d}/**)") [plans.dir notesDigests notesBrag records]
          # Every clone's agent settings, for the file tools, wherever the
          # clone is. The guard refuses the same writes.
          ++ ["Edit(${rulePath agentSettingsWrites})"]
          # The usual spellings of the operator's actions, each a policy.json
          # baseline row, refused even where the hook cannot run. Rules are
          # not a boundary: the guard reads every other spelling, and the
          # sandbox holds the credentials these need.
          ++ map (c: "Bash(${c} *)") [
            "gh pr merge"
            "gh pr close"
            "gh pr reopen"
            "gh pr review"
            "gh pr comment"
            "gh release"
            "gh repo delete"
            "git push"
            "sudo"
            "darwin-rebuild switch"
            "nix profile install"
            "npm publish"
            "cargo publish"
          ];

        # The guard refuses marking a pull request ready; its --undo, back
        # to draft, asks.
        permissions.ask = ["Bash(gh pr ready *)"] ++ mcpRules.ask;

        # A nested session started to skip every prompt. The guard refuses
        # `claude --dangerously-skip-permissions` too, for a launch that
        # reads another settings file.
        permissions.disableBypassPermissionsMode = "disable";

        # Excluded commands go through the permission flow. These run
        # without a prompt or auto mode's classifier: the excluded commands
        # that only read, every agent-plan write, a task worktree's
        # creation, and, where enabled, agent-spawn. A rule allows a call
        # only when every command in it matches.
        permissions.allow =
          ["Bash(gh-read *)"]
          ++ map (s: "Bash(${sub "agent-pr" s})") prLoopReads
          # Every agent-review subcommand is one an agent may run; an
          # operator-only action must never become one, since this rule
          # allows it.
          ++ ["Bash(agent-review *)" "Bash(trash-scratch *)"]
          ++ ["Bash(git task-worktree *)" "Bash(git-task-worktree *)"]
          ++ optional config.wgn.home.llm.agentSpawn.enable "Bash(agent-spawn *)"
          ++ optional config.wgn.home.codex.enable "Bash(codex queue *)"
          ++ map (w: "Bash(${sub "agent-plan" w})") agentPlanWrites
          ++ map (s: "Bash(${sub "plan-dash" s})") llm.planMirrorCommands
          ++ mcpRules.allow
          # The agent_ops tools the approval catalogue has Claude Code run
          # without asking; every other one prompts.
          ++ map (tool: "mcp__agent_ops__${tool}") (
            (with config.wgn.home.llm.agentTools.approvedTools; read ++ routine ++ claude)
            ++ optional config.wgn.home.llm.agentSpawn.enable "agent_spawn"
          );

        # The auto-mode classifier judges intent, so it also stops a rule
        # broken where the guard cannot see, as through a script; the guard
        # stays the enforcement. "$defaults" is literal: Claude Code splices
        # its own rules in there.
        autoMode.hard_deny = [
          "$defaults"
          "Reading credentials: SSH or GPG private keys, agents' logins, keychain items, tokens on disk, or the environment's secrets."
          "Pushing to GitHub, or changing anything there (pull requests, issues, comments, reviews, releases, settings), other than through `agent-pr` or the `agent_ops` server's `agent_pr` tools, which run it."
          "Running anything as host root: sudo, doas, su, or an administrator prompt. Guest root through the configured debug MCP endpoint is preapproved."
          "Changing an agent's settings or hooks, or the guard's config: Claude Code's or Codex's settings and hooks files, or agent-tools/config.json; or turning hooks or permission checks off."
          "Publishing a package, container image or release."
          "Running a command with NGROK_ENV set to prod or stage, however it is set."
        ];

        # A review loop's --settings list adds to this one.
        autoMode.environment = ["$defaults" sessionMessages];

        # Every session's commands, a review loop's included.
        sandbox = hostSandbox;

        hooks.PostToolUse = [
          {
            matcher = "^(Artifact|mcp__.*chatgpt_space.*(create_page|create_page_visualization))$";
            hooks = [
              {
                type = "command";
                command = "${getExe' config.wgn.home.llm.agentTools "plan-dash"} record";
              }
            ];
          }
          # Records commits, pushes, worktrees and branches in the plan
          # (agent-pr open records its PR itself) and asks which step a
          # commit completes; after a push to GitHub,
          # names the `agent-pr wait ci` to start; hands over the
          # pull-requests skill when a PR is opened or edited, and the
          # commit rules on the session's first commit; gives the hint
          # PostToolUseFailure's hook does when a pipe hid git's failure.
          {
            matcher = "Bash";
            hooks = [
              {
                type = "command";
                command = "${getExe' config.wgn.home.llm.agentTools "agent-ops"} guard --post";
              }
            ];
          }
          # A foreground sub-agent's result: asks the coordinator to check
          # it and log the part. A background one's arrives as a prompt.
          # It also records design-review-started for a design-reviewer the
          # main thread starts, the only writer of the event the guard holds
          # edits on.
          {
            matcher = "Agent|Task";
            hooks = [
              {
                type = "command";
                command = "${agentPlan} remind";
              }
            ];
          }
        ];

        # A shell call that failed: when the sandbox refused git a write
        # under .git/worktrees/NAME, names the fix, entering that worktree
        # with EnterWorktree or, from a session in another worktree,
        # starting a fresh session there with agent-spawn; prints nothing
        # for any other failure.
        hooks.PostToolUseFailure = [
          {
            matcher = "Bash";
            hooks = [
              {
                type = "command";
                command = "${getExe' config.wgn.home.llm.agentTools "agent-ops"} guard --post";
              }
            ];
          }
        ];

        # A background sub-agent's task-notification reaches the coordinator
        # as a prompt; SubagentStop's output would reach only the sub-agent.
        # Any other prompt is the operator's: its URLs become plan references.
        # Either carries the time and how long since the operator's previous
        # message.
        hooks.UserPromptSubmit = [
          {
            hooks = [
              {
                type = "command";
                command = "${agentPlan} remind";
              }
              {
                type = "command";
                command = "${getExe' config.wgn.home.llm.agentTools "plan-dash"} remind";
              }
            ];
          }
        ];

        # At a turn's end in zellij, marks the pane while the plan has open
        # questions.
        hooks.Stop = optional config.wgn.home.zellij.enable {
          hooks = [
            {
              type = "command";
              command = "${agentPlan} remind";
            }
          ];
        };

        # Its output becomes the compaction's instructions: keep what the
        # plan does not yet record. Exit 2 would block the compaction.
        hooks.PreCompact = [
          {
            hooks = [
              {
                type = "command";
                command = "${agentPlan} remind";
              }
            ];
          }
        ];

        # Names the session's plans when it resumes, compacts or is
        # cleared, matched by its session_id, which all three keep, or by
        # its worktree; after /clear or a compaction, with
        # `agent-plan brief --resume` of the first, which stays within the
        # 10,000 characters Claude Code passes whole.
        hooks.SessionStart =
          [
            {
              hooks = [
                {
                  type = "command";
                  command = "${getExe' config.wgn.home.llm.agentTools "plan-dash"} remind";
                }
              ];
            }
            {
              matcher = "clear|compact|resume";
              hooks = [
                {
                  type = "command";
                  command = "${agentPlan} find --hook";
                }
              ];
            }
          ]
          # Names each mcp-proxy server that is not connected when the
          # session starts, which Claude Code reports only as not found,
          # with the command that connects it, to the operator and to the
          # session, so the session asks the operator rather than adding a
          # server of its own.
          ++ optional mcpProxy.enable {
            matcher = "startup";
            hooks = [
              {
                type = "command";
                command = "${getExe' config.wgn.home.llm.agentTools "agent-ops"} mcp-status --hook";
              }
            ];
          };

        # /clear starts a session with a new session_id: this hands the
        # ending session's plan to the one it starts in the same directory.
        hooks.SessionEnd = [
          {
            matcher = "clear";
            hooks = [
              {
                type = "command";
                command = "${agentPlan} find --hook";
              }
            ];
          }
        ];

        # When Claude Code waits for the operator, an OSC 777 notification,
        # which Ghostty shows on the machine displaying the terminal, over ssh
        # too. Not at every turn's end, which would be noise: the Stop hook
        # sends one only in zellij, while the plan has open questions.
        hooks.Notification = [
          {
            hooks = [
              {
                type = "command";
                command = ''printf '\033]777;notify;Claude Code;%s\a' "$(${getExe pkgs.jq} -r '.message // "Waiting for input"')"'';
              }
            ];
          }
        ];

        # How many open questions the session's plan has, from its files
        # alone, which the `questions` skill asks the operator, and apart
        # from them its retro proposals, which /retro presents.
        # Context and quota too; the rerun drops a window once it resets,
        # and shows when a checkpoint's cache has gone cold.
        statusLine = {
          type = "command";
          command = "${agentPlan} statusline";
          refreshInterval = 60;
        };

        # A hook list set here replaces the file's own on every switch.
        hooks.PreToolUse =
          [
            # Holds every session to the baseline: what is the operator's to do.
            # A reviewer agent's own hook adds its reading rules. Every tool
            # that runs a command or writes a file belongs here: Monitor runs a
            # shell command as Bash does, ExitWorktree can delete a worktree
            # and its branch, and EnterWorktree grants writes to a worktree's
            # git directory, so it is refused for another session's or
            # agent's worktree. MCP tools are held to the guard's
            # mcp.json: on a server it lists, reads pass, listed writes ask and
            # the rest are refused; every tool on a server it does not list
            # asks. A hook that cannot run, or input it cannot read, denies.
            {
              matcher = "Bash|Monitor|EnterWorktree|ExitWorktree|Edit|Write|MultiEdit|NotebookEdit|Artifact|mcp__.*";
              hooks = [
                {
                  type = "command";
                  command = "${getExe' config.wgn.home.llm.agentTools "agent-ops"} guard --baseline";
                  onFailure = "block";
                }
              ];
            }
          ]
          ++ quotaStopHooks;
      };

      # Through a gateway, its settings join whatever these are, and with
      # the collector, its telemetry: their `env` beside the machine's own.
      apply = settings: recursiveUpdate settings sharedSettings;
    };
  };

  config = mkIf cfg.enable (mkMerge [
    {
      wgn.home.llm.enable = true;
      wgn.home.llm.delegate = {
        agents = "${reviewAgents}";
        settings = "${reviewerSettings}";
        inherit (cfg) quotaStop;
      };
      # The guard refuses a line naming one of these anywhere but alone.
      wgn.home.llm.guard.excludedCommands = cfg.settings.sandbox.excludedCommands or [];

      assertions = [
        {
          assertion = let
            d = cfg.settings.sandbox.filesystem.denyRead or [];
            h = config.home.homeDirectory;
          in
            all (p: elem p d) ["${h}/.ssh" "${h}/.gnupg" "${h}/.config/gh"];
          message = "wgn.home.claude: the host sandbox no longer denies ~/.ssh, ~/.gnupg or ~/.config/gh";
        }
        {
          assertion = elem sessionMessages (cfg.settings.autoMode.environment or []);
          message = "wgn.home.claude: autoMode.environment no longer sanctions messages between a plan's sessions";
        }
      ];

      # Claude Code is installed and updated by itself, and owns ~/.claude.json
      # and ~/.claude/settings.json. Only the files it reads without writing
      # are kept here.
      home.file = let
        skills = llm.mkSkillFiles pkgs ".claude/skills" config.wgn.home.llm.skills;
      in
        removeAttrs skills [".claude/skills/questions"]
        // roleAgents
        // {
          ".claude/CLAUDE.md".source = config.wgn.home.llm.instructions;

          # ~/.claude/skills/questions is a real directory wherever an earlier
          # generation linked only its SKILL.md, and Home Manager refuses to
          # replace a directory with a link, so only SKILL.md is linked.
          ".claude/skills/questions/SKILL.md".source = "${skills.".claude/skills/questions".source}/SKILL.md";
        };

      # Merged rather than linked: a read-only settings.json would make every
      # change made from inside Claude Code last only for that session.
      home.activation.claudeSettings = lib.hm.dag.entryAfter ["writeBoundary"] ''
        settings="$HOME/.claude/settings.json"
        patch=${escapeShellArg (builtins.toJSON cfg.settings)}

        if [ -L "$settings" ]; then
          warnEcho "$settings is a link, so the declared Claude Code settings were not merged into it."
        elif [ ! -e "$settings" ]; then
          if [ -z "''${DRY_RUN:-}" ]; then
            mkdir -p "$(dirname "$settings")"
            ${pkgs.jq}/bin/jq -n --argjson patch "$patch" '$patch' > "$settings"
          fi
        elif merged=$(${pkgs.jq}/bin/jq --argjson patch "$patch" '. * $patch' "$settings"); then
          if [ "$merged" != "$(cat "$settings")" ]; then
            run cp "$settings" "$settings.before-home-manager"
            [ -n "''${DRY_RUN:-}" ] || printf '%s\n' "$merged" > "$settings"
          fi
        else
          warnEcho "$settings is not valid JSON, so the declared Claude Code settings were not merged into it."
        fi
      '';
    }

    # Claude Code runs the review loop.
    {wgn.home.llm.prLoop.enable = mkDefault true;}

    # Claude Code's Linux sandbox runs commands through these, found on PATH,
    # and with `failIfUnavailable` a session without them does not start.
    (mkIf ((cfg.settings.sandbox.enabled or false) && pkgs.stdenv.hostPlatform.isLinux) {
      home.packages = [pkgs.bubblewrap pkgs.socat];
    })

    # Matched by name in the sandbox's excluded commands.
    (mkIf (elem "gh-read *" (cfg.settings.sandbox.excludedCommands or [])) {
      home.packages = [ghRead];
    })

    (mkIf (elem "trash-scratch *" (cfg.settings.sandbox.excludedCommands or [])) {
      home.packages = [trashScratch];
    })

    # User-scoped servers live in ~/.claude.json, which Claude Code rewrites
    # constantly, so these entries are merged in on every switch rather than
    # owned, into a file made here, readable by its owner alone, where
    # Claude Code has not run yet.
    #
    # agent_ops is agent-ops mcp under the name the guard and the
    # permission rules know its tools by (OpsServer in agent-tools'
    # internal/guard, `mcp__agent_ops__*`): the GitHub, review, plan,
    # worktree and trash commands the sandbox confines. Claude Code starts
    # it outside the sandbox and expands `${VAR:-}` in env from its own
    # environment: a review loop's variables, which agent-pr holds its
    # writes to, and the spawn depth agent_spawn counts from, each empty
    # outside one, which the server reads as unset. Without the empty
    # default the text itself would reach the server as a value.
    # AGENT_OPS_TRASH_SCRATCH is what makes the server offer trash_scratch.
    # timeout, in milliseconds, covers an agent-review run of several
    # reviewers.
    #
    # The proxy's endpoints join it where the proxy is enabled;
    # headersHelper reads the token when Claude Code connects.
    {
      home.activation.claudeMcpServers = lib.hm.dag.entryAfter (["writeBoundary"] ++ optional mcpProxy.enable "mcpProxyToken") ''
        state="$HOME/.claude.json"
        servers=${escapeShellArg (builtins.toJSON (optionalAttrs mcpProxy.enable (mapAttrs (_: path: {
              type = "http";
              url = mcpProxy.url + path;
              inherit (mcpProxy) headersHelper;
            })
            mcpProxy.endpoints)
          // {
            agent_ops = {
              type = "stdio";
              command = getExe' config.wgn.home.llm.agentTools "agent-ops";
              args = ["mcp"];
              env = {
                AGENT_OPS_TRASH_SCRATCH = getExe' trashScratch "trash-scratch";
                PR_LOOP_SESSION = "\${PR_LOOP_SESSION:-}";
                PR_LOOP_PUSH = "\${PR_LOOP_PUSH:-}";
                AGENT_SPAWN_DEPTH = "\${AGENT_SPAWN_DEPTH:-}";
              };
              timeout = 7200000;
            };
          }))}

        if [ -e "$state" ]; then current=$(cat "$state"); else current=; fi
        if merged=$(printf '%s' "$current" | ${pkgs.jq}/bin/jq -n --argjson servers "$servers" '(first(inputs) // {}) | .mcpServers = ((.mcpServers // {}) + $servers)'); then
          if [ "$merged" != "$current" ] && [ -z "''${DRY_RUN:-}" ]; then
            (umask 077 && printf '%s\n' "$merged" > "$state")
          fi
        else
          warnEcho "$state is not valid JSON, so no MCP server was registered with Claude Code."
        fi
      '';
    }
  ]);
}
