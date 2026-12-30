{
  config,
  lib,
  pkgs,
  ...
}:
with lib;
let
  cfg = config.wgn.home.codex;

  llm = import ../llm/lib.nix {inherit lib;};

  mcpProxy = config.wgn.home.mcp-proxy;
  otelCollector = config.wgn.home.otel-collector;

  registerMcpServers = pkgs.writers.writePython3 "codex-mcp-servers" {libraries = [pkgs.python3Packages.tomlkit];} ''
    import json
    import os
    import sys

    import tomlkit

    path = sys.argv[1]
    servers = json.loads(sys.argv[2])

    doc = tomlkit.document()
    if os.path.exists(path):
        with open(path) as f:
            doc = tomlkit.parse(f.read())

    tables = doc.setdefault("mcp_servers", tomlkit.table(is_super_table=True))
    changed = False
    for name, entry in servers.items():
        if tables.get(name) != entry:
            table = tomlkit.table()
            table.update(entry)
            tables[name] = table
            changed = True

    if changed:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(tomlkit.dumps(doc))
  '';

  # Sets keys of config.toml's [notice] table, keeping the rest of the file.
  setNotices = pkgs.writers.writePython3 "codex-notices" {libraries = [pkgs.python3Packages.tomlkit];} ''
    import json
    import os
    import sys

    import tomlkit

    path = sys.argv[1]
    notices = json.loads(sys.argv[2])

    doc = tomlkit.document()
    if os.path.exists(path):
        with open(path) as f:
            doc = tomlkit.parse(f.read())

    table = doc.setdefault("notice", tomlkit.table())
    changed = False
    for key, value in notices.items():
        if table.get(key) != value:
            table[key] = value
            changed = True

    if changed:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(tomlkit.dumps(doc))
  '';

  # Sets config.toml's top-level keys and its tables' keys from a JSON
  # object, keeping the rest of the file.
  setKeys = pkgs.writers.writePython3 "codex-set-keys" {libraries = [pkgs.python3Packages.tomlkit];} ''
    import json
    import os
    import sys

    import tomlkit

    path = sys.argv[1]
    keys = json.loads(sys.argv[2])

    doc = tomlkit.document()
    if os.path.exists(path):
        with open(path) as f:
            doc = tomlkit.parse(f.read())

    changed = False
    for key, value in keys.items():
        if isinstance(value, dict):
            table = doc.setdefault(key, tomlkit.table())
            for k, v in value.items():
                if table.get(k) != v:
                    table[k] = v
                    changed = True
        elif doc.get(key) != value:
            doc[key] = value
            changed = True

    if changed:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(tomlkit.dumps(doc))
  '';

  # The role agents Claude Code starts (llm.agentFiles), as Codex roles:
  # ~/.codex/agents/NAME.toml, which spawn_agent's agent_type names. Codex
  # takes a role's prompt and effort but no tools or hooks of its own, and a
  # spawned agent runs in its parent's sandbox whatever sandbox_mode its
  # role sets, so no role can hold an agent to reading. The reviewers, whose
  # agent files set `tools`, are left out: Codex sessions run them headless
  # through agent-review's Claude (`agent-review --reviewer TYPE`). Codex
  # preloads no skills, so the prompt names those its agent file lists.
  roles = mapAttrs' (name: a:
    nameValuePair ".codex/agents/${name}.toml" {
      source = (pkgs.formats.toml {}).generate "codex-role-${name}.toml" ({
          inherit name;
          description = a.field "description";
          developer_instructions =
            optionalString (a.skills != []) "Load these skills before anything else: ${concatStringsSep ", " a.skills}.\n\n"
            + a.prompt;
        }
        // optionalAttrs (a.field "effort" != null) {model_reasoning_effort = a.field "effort";});
    }) (filterAttrs (_: a: a.field "tools" == null) (llm.agentFiles pkgs (getExe' config.wgn.home.llm.agentTools "agent-ops")));

  plans = config.wgn.home.llm.plans;

  # What agent-plan alone writes: the plans, and its digests and brag files.
  notesReadOnly = [plans.dir "${plans.repository.path}/digests" "${plans.repository.path}/brag"];
  sandboxLists = config.wgn.home.llm.sandbox;
  darwin = pkgs.stdenv.hostPlatform.isDarwin;

  # The shared denies Codex leaves out, which the assertion names so that
  # no other goes missing.
  omittedDenies =
    # It holds the git.inc template, which git must read on macOS;
    # deniedPaths denies everything else under it instead.
    optional (sandboxLists.allowedReads != []) "/private/var/folders/*/*/T/secrets.d"
    # Under ~/.ssh, which is denied whole.
    ++ [plans.repository.key];

  # The shared deny-read list as Codex takes it. Codex emits its deny rules
  # after every grant, so no read can be carved out of one: a path holding
  # one of sandboxLists.allowedReads, since git dies on an include it
  # cannot read, is replaced by denies of everything under it but the path
  # to that read, level by level. A path under another is left out, which
  # Linux's sandbox cannot mount inside the one it hides. A deny holding a
  # glob matches only the path itself in Codex, so `/**` is added for what
  # lies under it.
  deniedPaths = let
    under = p: d: p == d || hasPrefix "${d}/" p;
    holdsAllowedRead = p: any (r: under r p) sandboxLists.allowedReads;
    nested = p: any (d: d != p && under p d) sandboxLists.deniedReads;
    hasGlob = p: match ".*[][*?{}].*" p != null;
    anyOf = k: concatStrings (genList (_: "?") k);
    # Globs for every name of one path component but `name`: shorter,
    # longer, and of its length differing in one character. Codex's
    # `[!…]` matches `/` unless the class names it.
    otherNames = name: let
      n = stringLength name;
      chars = stringToCharacters name;
    in
      genList (k: anyOf (k + 1)) (n - 1)
      ++ [(anyOf (n + 1) + "*")]
      ++ genList (i: anyOf i + "[!/${elemAt chars i}]" + anyOf (n - 1 - i)) n;
    # User IDs and generations admit 1–20 ASCII digits. Fixed positions
    # avoid Seatbelt's false positives with `*[!/0-9]*` in a deny glob.
    carve = prefix: components:
      optionals (components != []) (
        (
          if head components == "*"
          then genList (i: "${prefix}/${anyOf i}[!/0-9]*") 20 ++ ["${prefix}/${anyOf 21}*"]
          else map (o: "${prefix}/${o}") (otherNames (head components))
        )
        ++ carve "${prefix}/${head components}" (tail components)
      );
    carved = d:
      concatMap (r: carve d (splitString "/" (removePrefix "${d}/" r)))
      (filter (r: hasPrefix "${d}/" r) sandboxLists.allowedReads);
  in
    concatMap (p: [p] ++ optional (hasGlob p) "${p}/**") (
      filter (p: !holdsAllowedRead p && !nested p) sandboxLists.deniedReads
      ++ concatMap carved (filter holdsAllowedRead sandboxLists.deniedReads)
    );

  # Whether Codex's deny `pattern` covers `path`, as Codex 0.165 turns a
  # glob into a Seatbelt regex (codex-rs/sandboxing/src/seatbelt.rs,
  # seatbelt_regex_for_glob), for the syntax used here: `*`, `**`, `?` and
  # `[!…]`. A pattern without a glob covers what lies under it too.
  codexDenies = pattern: path: let
    special = ["." "+" "(" ")" "{" "}" "|" "^" "$" "\\"];
    go = cs:
      if cs == []
      then ""
      else let
        c = head cs;
        rest = tail cs;
      in
        if c == "*" && rest != [] && head rest == "*"
        then
          if tail rest != [] && head (tail rest) == "/"
          then "(.*/)?" + go (tail (tail rest))
          else ".*" + go (tail rest)
        else if c == "*"
        then "[^/]*" + go rest
        else if c == "?"
        then "[^/]" + go rest
        else if c == "["
        then let
          end = lists.findFirstIndex (x: x == "]") 0 rest;
          class = take end rest;
        in
          "["
          + concatStrings (
            if class != [] && head class == "!"
            then ["^"] ++ tail class
            else class
          )
          + "]"
          + go (drop (end + 1) rest)
        else optionalString (elem c special) "\\" + c + go rest;
    expanded =
      if hasPrefix "~/" pattern
      then "${config.home.homeDirectory}/${removePrefix "~/" pattern}"
      else pattern;
    glob = match ".*[][*?].*" expanded != null;
  in
    match (go (stringToCharacters expanded) + optionalString (!glob) "(/.*)?") path != null;

  # The shell commands Codex asks before running outside its sandbox, as
  # Codex rule prefixes: each writes what the sandbox denies (the
  # repository's .git/worktrees, Codex's own state, the plans directory)
  # and an approved run completes. agent-plan's are its subcommands that
  # write a plan's files, its log or its lock, or a digest or brag file;
  # never sync, init or reseal: sync pushes and init clones with the notes
  # deploy key, and reseal is the operator's. agent-pr, agent-review and
  # agent-spawn are left out: they need the gh login, the reviewers'
  # credentials or the Emacs server, which no command in the profile
  # reaches, approved or not, so they run as agent-ops mcp's tools.
  mirrorPrefixes = map (command: ["plan-dash" command]) llm.planMirrorCommands;
  promptPrefixes =
    [["git" "task-worktree"] ["git-task-worktree"] ["codex" "queue"]]
    ++ map (write: ["agent-plan" write]) [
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
  promptRules =
    concatMapStrings (p: ''
      prefix_rule(pattern=${builtins.toJSON p}, decision="prompt")
    '')
    promptPrefixes
    + concatMapStrings (p: ''
      prefix_rule(pattern=${builtins.toJSON p}, decision="allow")
    '')
    mirrorPrefixes;
  promptRulesFile = pkgs.writeText "codex-nix.rules" promptRules;

  # Commands' temporary directory on macOS, in place of the per-user one,
  # which holds the decrypted secrets and is read-only to them.
  commandTmpdir = "${config.xdg.cacheHome}/codex/tmp";

  # Codex installs itself under ~/.local/bin.
  codexBin = "${config.home.homeDirectory}/.local/bin";
in {
  options.wgn.home.codex = {
    enable = mkEnableOption "Enables my Codex skills for home-manager";

    gitStage = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Whether agent_ops' `git_stage` stages: it then runs its Git child in
        a sandbox profile of its own, which may write only a private
        directory and never read the shared objects, after a probe in that
        sandbox shows it cannot write the repository, and installs the
        result. Off, every call is refused before it touches the repository.
        Enabling it also preapproves the tool. Its safety rests on Codex
        enforcing that profile and on the guard's hook giving
        each call a grant bound to its session and agent. Enable it only
        where a Codex session has staged through it from the main agent and
        from a sub-agent.
      '';
    };

    quotaStop = mkOption {
      type = types.nullOr (types.ints.between 1 100);
      # Through a gateway Codex spends the gateway's quota, not the OpenAI
      # account's windows that codex-usage reads.
      default =
        if config.wgn.home.llm.gateway == "none"
        then 90
        else null;
      defaultText = literalExpression ''if config.wgn.home.llm.gateway == "none" then 90 else null'';

      description = ''
        The share of a Codex account quota window, in percent, at which
        every Codex session stops. `agent-plan codex-usage` records the
        account's windows every minute from a launchd agent (a systemd
        timer on Linux), outside every session. While a window recorded in
        the last five minutes, and not yet reset, is at or above this share,
        the PreToolUse hook `agent-plan quota-stop --harness codex` refuses
        every tool call but `update_plan`, `request_user_input`,
        `wait_agent`, `close_agent`, the `agent_ops` server's `agent_plan`
        tools and `agent-plan` alone on its line, and
        tells the session to end its turn for the operator to resume after
        the reset. Codex trusts the hook only once it is approved with
        /hooks, again after this value changes. Nothing in a session lifts
        the stop; null turns it off at the next switch. Must be null
        through a gateway ({option}`wgn.home.llm.gateway`).
      '';
    };

    sandbox = mkOption {
      type = (pkgs.formats.json {}).type;
      internal = true;
      default = {
        default_permissions = "wgn";
        permissions.wgn = {
          extends = ":workspace";
          filesystem =
            genAttrs deniedPaths (_: "deny")
            # Read-only even when the notes repository is the workspace. A
            # run the operator approves with `require_escalated` keeps only
            # the denies, so agent-plan writes these through one; a deny
            # would stop it too, and hide the plans from reads.
            // genAttrs notesReadOnly (_: "read")
            // genAttrs sandboxLists.toolCaches (_: "write")
            # The task worktrees Claude Code writes too; the .env denies
            # above still hold, as Codex emits denies after every grant. A
            # worktree's `.git` link and agent settings cannot be carved
            # out as read-only: Codex takes a glob key with `deny` alone,
            # so the guard holds them, as it does in Claude Code's sandbox
            # beyond its agents.json deny.
            // {${sandboxLists.worktrees} = "write";}
            // genAttrs sandboxLists.writableRoots (_: "write")
            # On macOS sops-nix decrypts under the per-user temporary
            # directory, where a command could otherwise rewrite the git.inc
            # template git includes; commands write commandTmpdir instead.
            # A run the operator approves with `require_escalated` writes
            # everywhere but the denied paths, git.inc included.
            // optionalAttrs darwin {
              ":tmpdir" = "read";
              ${commandTmpdir} = "write";
            };
          # Commands reach the network only through Codex's proxy, which
          # lets through these domains alone. The proxy runs only while
          # features.network_proxy is on: with it off, as `--disable
          # network_proxy` or a project's config.toml can set, this network
          # is unfiltered. A session whose proxy fails to start fails.
          network =
            {
              enabled = true;
              domains = genAttrs sandboxLists.allowedDomains (_: "allow");
              # Test servers on loopback, as in Claude Code's sandbox.
              allow_local_binding = true;
            }
            # Each socket's reason is beside its entry in
            # wgn.home.llm.sandbox.allowedSockets.
            // optionalAttrs darwin {
              unix_sockets = genAttrs sandboxLists.allowedSockets (_: "allow");
            };
        };
        # Starts the proxy for a profile whose network is enabled; without
        # it, that network is unfiltered.
        features.network_proxy = true;
        # Codex asks the operator, not a reviewer model, when a command
        # needs more than the profile gives; without this, a project Codex
        # does not trust gets no prompts.
        approval_policy = "on-request";
        approvals_reviewer = "user";
        # Commands inherit Codex's whole environment but these.
        shell_environment_policy =
          {
            filters = genAttrs sandboxLists.deniedEnvVars (_: "exclude");
          }
          // optionalAttrs darwin {
            set.TMPDIR = commandTmpdir;
          };
      };

      description = ''
        The permission profile every interactive Codex session's commands
        run in, merged into ~/.codex/config.toml on every switch, so that it
        never rests on what Codex chooses for a trusted project. An
        assertion holds it to denying {option}`wgn.home.llm.sandbox.deniedReads`,
        reaching only {option}`wgn.home.llm.sandbox.allowedDomains`, and
        leaving out {option}`wgn.home.llm.sandbox.deniedEnvVars`. The
        domains hold only while `features.network_proxy` is on: Codex
        0.165 enforces a proxy regardless of it only from an administrator's
        requirements.toml, which a home configuration cannot write.
      '';
    };
  };

  config = mkIf cfg.enable (mkMerge [
    {
      wgn.home.llm.enable = true;
      # Codex runs the review loop too.
      wgn.home.llm.prLoop.enable = mkDefault true;

      # Codex is installed and updated by itself, and writes ~/.codex/config.toml
      # to record project trust, MCP servers and model choice. Generating that
      # file is what stops it being able to.
      home.file =
        llm.mkSkillFiles pkgs ".codex/skills" config.wgn.home.llm.skills
        // roles
        // {
          ".codex/cheap-model".text =
            (
              if config.wgn.home.llm.gateway == "ngrok-ai"
              then config.wgn.home.llm.ngrokAi.models.fast
              else "gpt-6-luna"
            )
            + "\n";

          # Codex skips this when an AGENTS.override.md beside it is non-empty.
          # Claude Code's own system prompt gives what AGENTS.codex.md says,
          # so only Codex reads it.
          ".codex/AGENTS.md".text =
            builtins.readFile config.wgn.home.llm.instructions
            + "\n"
            + builtins.readFile ../llm/AGENTS.codex.md;

          # Holds every session to the baseline guard. Codex skips a hook
          # until it is trusted with /hooks, and trust follows the hook's
          # hash, so the command names `agent-ops` on PATH rather than a store
          # path that changes with every rebuild. Codex adds these to any
          # other layer's hooks.
          ".codex/hooks.json".text = builtins.toJSON {
            # Records commits, pushes, worktrees and branches in the plan
            # (agent-pr open, which Codex runs as an MCP tool no hook sees,
            # records its PR itself) and asks which step a commit completes;
            # after a shell push to GitHub, names the `agent-pr wait ci` to
            # start; hands over the pull-requests skill when a shell call
            # opens or edits a PR, and the
            # commit rules on the session's first commit. Codex names every
            # shell call Bash.
            hooks.PostToolUse = [
              {
                matcher = "^(Artifact|.*chatgpt_space.*(create_page|create_page_visualization))$";
                hooks = [
                  {
                    type = "command";
                    command = "plan-dash record";
                  }
                ];
              }
              {
                matcher = "Bash";
                hooks = [
                  {
                    type = "command";
                    command = "agent-ops guard --post";
                  }
                ];
              }
              # wait_agent hands the coordinator a sub-agent's result: asks
              # it to check the report and log the part. SubagentStop's
              # output reaches only the sub-agent.
              {
                matcher = "wait_agent";
                hooks = [
                  {
                    type = "command";
                    command = "agent-plan remind --harness codex";
                  }
                ];
              }
            ];
            # PreCompact can add no context, so after a compaction
            # (source "compact", which agent-plan checks) asks for the plan
            # to be brought up to date. Names the session's plans, matched
            # by Codex session or by worktree, with the brief of the one
            # plan when only one matches.
            hooks.SessionStart = [
              {
                hooks = [
                  {
                    type = "command";
                    command = "agent-plan remind --harness codex";
                  }
                  {
                    type = "command";
                    command = "agent-plan find --hook --harness codex";
                  }
                  {
                    type = "command";
                    command = "plan-dash remind";
                  }
                ];
              }
            ];
            # The operator's prompt: its URLs become plan references. A
            # sub-agent's turn carries agent_id, which agent-plan skips.
            # Carries the time and how long since the operator's previous
            # message. Files each line the operator ran with ! since the
            # agent last spoke that exited non-zero as a papercut in the
            # plan: no hook sees such a line when it runs.
            hooks.UserPromptSubmit = [
              {
                hooks = [
                  {
                    type = "command";
                    command = "plan-dash remind";
                  }
                  {
                    type = "command";
                    command = "agent-plan remind --harness codex";
                  }
                ];
              }
            ];
            hooks.PreToolUse =
              [
                {
                  matcher = ".*";
                  hooks = [
                    {
                      type = "command";
                      command = "agent-ops guard --baseline";
                    }
                  ];
                }
              ]
              ++ optional (cfg.quotaStop != null) {
                matcher = ".*";
                hooks = [
                  {
                    type = "command";
                    command = "agent-plan quota-stop --harness codex --threshold ${toString cfg.quotaStop}";
                  }
                ];
              };
          };
        };
    }

    # Pins interactive sessions' sandbox to the profile above; the guard
    # hook holds the rest of what Codex may do. agent-review's
    # `codex exec --ignore-user-config` reads none of it. Merged into the
    # config.toml Codex writes, whose `default_permissions` wins over a
    # `sandbox_mode` in the same file but not over `--sandbox` or a
    # project's config.toml.
    {
      assertions = [
        {
          assertion = let
            profile = cfg.sandbox.permissions.${cfg.sandbox.default_permissions or ""} or {};
            denied = p: (profile.filesystem.${p} or null) == "deny";
            filters = cfg.sandbox.shell_environment_policy.filters or {};
            coveredByDeny = path: any (p: denied p && codexDenies p path) (attrNames profile.filesystem);
            # Paths under where sops-nix decrypts: on macOS git.inc stays
            # readable, and every other one, named or not, is denied.
            secretSamples = let
              root =
                if darwin
                then "/private/var/folders/ab/cd/T/secrets.d"
                else "/run/user/1000/secrets.d";
            in {
              allowed =
                optionals (sandboxLists.allowedReads != [])
                (map (n: "${root}/${n}/rendered/git.inc") ["1" "111" "11111111111111111111"]);
              denied =
                [
                  "${root}/age-keys.txt"
                  "${root}/3/notes-deploy-key"
                  "${root}/3/a-new-secret"
                  "${root}/3/rendered/ssh.inc"
                  "${root}/3/rendered/git.inc.bak"
                  "${root}/3/rendered/git.in"
                  "${root}/3/renderedx/git.inc"
                  "${root}/x1/rendered/git.inc"
                  "${root}/12x3/rendered/git.inc"
                  "${root}/1111111111111111111x/rendered/git.inc"
                  "${root}/111111111111111111111/rendered/git.inc"
                ]
                ++ optionals (!darwin) [
                  "/run/user/1000/gnupg/S.gpg-agent"
                  "/run/user/1000/bus"
                  "/run/user/1000/secrets.dx"
                  "/run/user/me/secrets.d/3/rendered/git.inc"
                  "/run/user/12x3/secrets.d/3/rendered/git.inc"
                  "/run/user/111111111111111111111/secrets.d/3/rendered/git.inc"
                ];
            };
          in
            (profile.extends or null)
            == ":workspace"
            && all denied (subtractLists omittedDenies sandboxLists.deniedReads)
            && !(any denied omittedDenies)
            && all coveredByDeny secretSamples.denied
            && !(any coveredByDeny secretSamples.allowed)
            # Codex's Linux sandbox walks the directory above each deny glob
            # when it starts, and stops on any entry it cannot read, such as
            # systemd's /run/user/UID/systemd/inaccessible; a glob there also
            # hides only regular files, never an agent's socket. So /run/user
            # is denied whole, with no glob under it.
            && (darwin || (denied "/run/user" && !(any (hasPrefix "/run/user/") (attrNames profile.filesystem))))
            && (profile.filesystem.${sandboxLists.worktrees} or null) == "write"
            && coveredByDeny "${config.home.homeDirectory}/.claude/worktrees/x/.env"
            # Codex refuses to start on a glob key with any access but
            # `deny`: `read` and `write` take an exact path or a trailing `/**`.
            && all (p: match ".*[][*?{}].*" (removeSuffix "/**" p) == null || profile.filesystem.${p} == "deny") (attrNames profile.filesystem)
            && all (d: (profile.filesystem.${d} or null) == "read") notesReadOnly
            && all (v: (filters.${v} or null) == "exclude") sandboxLists.deniedEnvVars
            && (darwin -> (profile.filesystem.":tmpdir" or null) == "read")
            && (profile.network.enabled or null) == true
            && (cfg.sandbox.features.network_proxy or null) == true
            && (profile.network.domains or null) == genAttrs sandboxLists.allowedDomains (_: "allow")
            && (profile.network.unix_sockets or {}) == genAttrs (optionals darwin sandboxLists.allowedSockets) (_: "allow")
            && hasInfix (escapeShellArg (builtins.toJSON cfg.sandbox)) config.home.activation.codexSandbox.data;
          message = "wgn.home.codex: interactive Codex must run in a profile extending :workspace that denies wgn.home.llm.sandbox.deniedReads and reaches only wgn.home.llm.sandbox.allowedDomains through Codex's proxy and, on macOS, only the Unix sockets in wgn.home.llm.sandbox.allowedSockets, written into config.toml";
        }
      ];

      # Missing ancestors become file masks in Codex's Linux sandbox.
      # Keep literal deny parents real so sibling masks cannot overlap.
      # .aws also needs to exist: Codex's automatic metadata directory mask
      # otherwise conflicts with the file mask for our explicit deny.
      # A missing read-only path gets an empty file while a command runs,
      # which agent-plan in another session refuses as a directory, so the
      # notes' read-only directories are real once agentPlans has cloned
      # the repository.
      home.activation.codexSandboxParents = let
        home = config.home.homeDirectory;
        filesystem = cfg.sandbox.permissions.wgn.filesystem;
        paths =
          map (p:
            if hasPrefix "~/" p
            then "${home}/${removePrefix "~/" p}"
            else p)
          (attrNames (filterAttrs (p: access: access == "deny" && match ".*[][*?{}].*" p == null) filesystem));
        parents = unique (map (p: builtins.dirOf (removePrefix "${home}/" p)) (filter (hasPrefix "${home}/") paths));
        shellPath = p:
          if hasPrefix "${home}/" p
          then ''"$HOME"/${escapeShellArg (removePrefix "${home}/" p)}''
          else escapeShellArg p;
      in
        mkIf (!darwin) {
          after = ["writeBoundary" "agentPlans"];
          before = ["codexSandbox"];
          data = ''
            if [ -z "''${DRY_RUN:-}" ]; then
              mkdir -p -- "$HOME/.aws" ${concatMapStringsSep " " (p: ''"$HOME"/${escapeShellArg p}'') parents}
              if [ -e ${shellPath "${plans.repository.path}/.git"} ]; then
                for dir in ${concatMapStringsSep " " shellPath notesReadOnly}; do
                  mkdir -p -- "$dir" || warnEcho "Codex's read-only directory $dir was not made."
                done
              fi
            fi
          '';
        };

      home.activation.codexSandbox = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setKeys} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON cfg.sandbox)} \
            || warnEcho "Codex's permission profile was not written."
          ${optionalString darwin "mkdir -p ${escapeShellArg commandTmpdir}"}
        fi
      '';
    }

    # agent-plan's writes need what the profile withholds: the plans
    # directory. Codex keeps a command sandboxed under any allow rule while
    # the profile denies reads, so the operator approves each run instead:
    # a prompt rule asks every time, and outranks an allow rule a past
    # approval saved to default.rules. Approved, a command run with
    # `require_escalated` writes beyond the workspace but still cannot read
    # the denied paths, and the proxy asks again for a host it does not
    # allow.
    {
      # Codex discovers regular .rules files only, not Home Manager symlinks.
      # Run after linkGeneration removes the old managed symlink.
      home.activation.codexRules = lib.hm.dag.entryAfter ["linkGeneration"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${pkgs.coreutils}/bin/install -D -m 600 ${promptRulesFile} "$HOME/.codex/rules/nix.rules"
        fi
      '';

      assertions = [
        {
          assertion =
            (cfg.sandbox.approval_policy or null)
            == "on-request"
            && (cfg.sandbox.approvals_reviewer or null) == "user"
            && elem "linkGeneration" config.home.activation.codexRules.after
            && hasInfix (builtins.unsafeDiscardStringContext "${promptRulesFile}") config.home.activation.codexRules.data
            && hasInfix ''pattern=["agent-plan","log"], decision="prompt"'' promptRules
            && hasInfix (escapeShellArg (builtins.toJSON cfg.sandbox)) config.home.activation.codexSandbox.data;
          message = "wgn.home.codex: shell agent-plan writes must retain prompt rules in ~/.codex/rules/nix.rules";
        }
      ];
    }

    # agent-ops mcp, as the MCP server agent_ops, the name the guard lets its
    # tools through under (OpsServer in agent-tools' internal/guard): the
    # GitHub, review and plan commands the profile confines. Codex
    # starts it as a process of its own, outside that sandbox, with only
    # its core environment (HOME, PATH, TMPDIR and the like) and the
    # variables env_vars names: a review loop's, which agent-pr holds its
    # writes to, and the spawn depth agent_spawn counts from. The approval
    # catalogue's read and routine tools are preapproved, as in Claude
    # Code, and agent_spawn where wgn.home.llm.agentSpawn enables it.
    # Validated gitStage enables its scoped staging tool; review-loop
    # preapproves the catalogue's loop tools for its session. Other calls
    # prompt. A PermissionRequest hook cannot answer those prompts.
    # tool_timeout_sec covers an agent-review run of several reviewers.
    # Merged into the config.toml Codex writes, the entry replaced whole.
    (let
      inherit (config.wgn.home.llm.agentTools) approvedTools;
      approvals =
        genAttrs (approvedTools.read ++ approvedTools.routine) (_: {approval_mode = "approve";})
        // optionalAttrs config.wgn.home.llm.agentSpawn.enable {agent_spawn.approval_mode = "approve";}
        // optionalAttrs cfg.gitStage {git_stage.approval_mode = "approve";};
      opsServer = {
        command = getExe' config.wgn.home.llm.agentTools "agent-ops";
        args = ["mcp"];
        # The Codex whose sandbox confines git_stage's Git child, by
        # absolute path: a launcher found on PATH could be one a sandboxed
        # command planted. Without it git_stage refuses (cfg.gitStage).
        env = optionalAttrs cfg.gitStage {
          PR_LOOP_CODEX = "${codexBin}/codex";
          PR_LOOP_CODEX_DENIALS =
            pkgs.writeText "git-stage-denials.json"
            (builtins.toJSON (filterAttrs (_: access: access == "deny") cfg.sandbox.permissions.${cfg.sandbox.default_permissions}.filesystem));
        };
        env_vars = ["PR_LOOP_SESSION" "PR_LOOP_PUSH" "AGENT_SPAWN_DEPTH"];
        default_tools_approval_mode = "prompt";
        tools = approvals;
        tool_timeout_sec = 7200;
      };
      servers = builtins.toJSON {agent_ops = opsServer;};
      hooks = builtins.fromJSON config.home.file.".codex/hooks.json".text;
    in {
      home.activation.codexOpsServer = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${registerMcpServers} "$HOME/.codex/config.toml" ${escapeShellArg servers} \
            || warnEcho "agent-ops mcp was not registered with Codex."
        fi
      '';

      assertions = [
        {
          assertion =
            opsServer.default_tools_approval_mode
            == "prompt"
            && opsServer.tools == approvals
            && !(hooks.hooks ? PermissionRequest)
            # hasInfix takes no string naming a store path.
            && hasInfix (unsafeDiscardStringContext (escapeShellArg servers))
            (unsafeDiscardStringContext config.home.activation.codexOpsServer.data);
          message = "wgn.home.codex: only the approval catalogue's read and routine tools, and enabled spawn/staging tools, are preapproved; other agent_ops tools require prompt and no PermissionRequest hook";
        }
      ];
    })

    # Every interactive session, and each sub-agent started without a role,
    # reasons at high effort, as Claude Code's sub-agents do. Merged into the
    # config.toml Codex writes, so an effort chosen in /model lasts until
    # the next switch.
    {
      home.activation.codexEffort = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setKeys} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON {model_reasoning_effort = "high";})} \
            || warnEcho "Codex's reasoning effort was not set."
        fi
      '';
    }

    # Near a rate limit Codex offers to switch the running session to a
    # cheaper model, which is the operator's call alone. Merged into the
    # config.toml Codex writes.
    {
      home.activation.codexNotices = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setNotices} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON {hide_rate_limit_model_nudge = true;})} \
            || warnEcho "Codex's offer to switch models near a rate limit was not hidden."
        fi
      '';
    }

    # The TUI footer's status line, as /statusline sets it: the share of
    # the context used, as Claude Code's status line shows it, and the
    # usage remaining in the 5-hour and weekly rate-limit windows, where
    # Claude Code shows the share used. Codex leaves an item out when it
    # does not know its value. The list replaces Codex's default items, so
    # it names the model and directory too. Item names and what they show
    # are codex-cli 0.165's; Codex's docs list the items but not their
    # identifiers.
    # Merged into the config.toml Codex writes, so /statusline lasts until
    # the next switch.
    {
      home.activation.codexStatusLine = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setKeys} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON {
          tui.status_line = ["model-with-reasoning" "current-dir" "context-used" "five-hour-limit" "weekly-limit"];
        })} \
            || warnEcho "Codex's status line was not set."
        fi
      '';
    }

    # Through the ngrok.ai gateway (wgn.home.llm.gateway), interactive Codex
    # and codex-acp use it as their model provider, whose auth command reads
    # the key, so no login and no environment holds it. Memories are off:
    # they run on a built-in OpenAI model the gateway does not serve. So
    # are Codex's analytics, which go to OpenAI, not the gateway.
    # Merged into the config.toml Codex writes.
    (mkIf (config.wgn.home.llm.gateway == "ngrok-ai") (let
      inherit (config.wgn.home.llm) ngrokAi;
      inherit (ngrokAi) provider;
    in {
      home.activation.codexGateway = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setKeys} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON {
          model_provider = provider.id;
          model = ngrokAi.models.primary;
          review_model = ngrokAi.models.review;
          model_context_window = config.wgn.home.llm.contextWindow;
          model_providers.${provider.id} = {
            inherit (provider) name;
            base_url = provider.baseURL;
            wire_api = "responses";
            auth = {
              command = provider.authCommand;
              args = provider.authArgs;
            };
          };
          features.memories = false;
          analytics.enabled = false;
        })} \
            || warnEcho "Codex was not pointed at the ngrok.ai gateway."
        fi
      '';
    }))

    # Merged into the config.toml Codex writes, keeping its formatting and
    # everything else in it. Each named entry is replaced whole.
    # http_headers_helper reads the token when Codex connects.
    (mkIf mcpProxy.enable (let
      approvals = name: let
        service = pkgs.agent-tools.mcpTools.${name} or {};
      in
        genAttrs ((service.reads or []) ++ (service.preapprovedWrites or [])) (_: {approval_mode = "approve";});
      servers =
        mapAttrs (name: path:
          {
            url = mcpProxy.url + path;
            http_headers_helper = mcpProxy.headersHelper;
            default_tools_approval_mode = "prompt";
            tools = approvals name;
          }
          // optionalAttrs (elem name ["parallels" "lima" "debug"]) {
            tool_timeout_sec = 370;
          })
        mcpProxy.endpoints;
      payload = escapeShellArg (builtins.toJSON servers);
    in {
      home.activation.codexMcpServers = lib.hm.dag.entryAfter ["writeBoundary" "mcpProxyToken"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${registerMcpServers} "$HOME/.codex/config.toml" ${payload} \
            || warnEcho "The MCP proxy was not registered with Codex."
        fi
      '';

      assertions = [
        {
          assertion =
            all (name:
              servers.${name}.default_tools_approval_mode
              == "prompt"
              && servers.${name}.tools == approvals name
              && hasInfix (unsafeDiscardStringContext payload)
              (unsafeDiscardStringContext config.home.activation.codexMcpServers.data))
            (attrNames servers);
          message = "wgn.home.codex: native MCP approval must preapprove exactly catalogued reads and explicitly authorized writes, with a prompt default";
        }
      ];
    }))

    # Metrics alone, to the local collector: Codex's events
    # (codex.tool_result) carry tool output, so its log exporter stays off,
    # as do traces, prompts and responses, each set explicitly since
    # setKeys keeps any other value already in the file. Its metrics go
    # here in place of OpenAI's statsig. `analytics.enabled = false`, which
    # the gateway sets, turns these metrics off too. Merged into the
    # config.toml Codex writes.
    (mkIf otelCollector.enable (let
      keys.otel = {
        exporter = "none";
        trace_exporter = "none";
        log_user_prompt = false;
        # Unlisted in Codex's docs; codex-cli 0.165 reads it.
        log_agent_responses = false;
        metrics_exporter.otlp-http = {
          endpoint = "${otelCollector.url}/v1/metrics";
          protocol = "binary";
        };
      };
    in {
      home.activation.codexOtel = lib.hm.dag.entryAfter ["writeBoundary"] ''
        if [ -z "''${DRY_RUN:-}" ]; then
          ${setKeys} "$HOME/.codex/config.toml" ${escapeShellArg (builtins.toJSON keys)} \
            || warnEcho "Codex's telemetry was not pointed at the local collector."
        fi
      '';

      assertions = [
        {
          assertion = let
            o = keys.otel;
          in
            o.exporter
            == "none"
            && o.trace_exporter == "none"
            && o.log_user_prompt == false
            && (o.log_agent_responses or null) == false
            && attrNames o.metrics_exporter == ["otlp-http"]
            && hasPrefix "http://127.0.0.1:" o.metrics_exporter.otlp-http.endpoint;
          message = "wgn.home.codex: Codex must export only metrics, to the collector on loopback, with no logs, traces, prompts or responses";
        }
      ];
    }))

    # Records the Codex account's quota windows for the quota stop's hook.
    # codex-usage needs Codex's login and the network, which a session's
    # sandbox denies, so it runs here, outside every session.
    (mkIf (cfg.quotaStop != null) (let
      agentPlan = getExe' config.wgn.home.llm.agentTools "agent-plan";
      path = "${codexBin}:/usr/bin:/bin";
    in {
      assertions = [
        {
          assertion = config.wgn.home.llm.gateway == "none";
          message = "wgn.home.codex.quotaStop must be null through a gateway (wgn.home.llm.gateway): Codex then spends the gateway's quota, not the OpenAI account's windows codex-usage reads.";
        }
      ];

      launchd.agents.agent-plan-codex-usage = mkIf pkgs.stdenv.hostPlatform.isDarwin {
        enable = true;
        config = {
          ProgramArguments = [agentPlan "codex-usage"];
          RunAtLoad = true;
          StartInterval = 60;
          ProcessType = "Background";
          EnvironmentVariables.PATH = path;
          StandardOutPath = "/tmp/agent-plan-codex-usage.log";
          StandardErrorPath = "/tmp/agent-plan-codex-usage.log";
        };
      };

      systemd.user = mkIf pkgs.stdenv.hostPlatform.isLinux {
        timers.agent-plan-codex-usage = {
          Unit.Description = "Record the Codex account's quota windows every minute";
          Timer = {
            OnActiveSec = "1min";
            OnUnitActiveSec = "1min";
          };
          Install.WantedBy = ["timers.target"];
        };

        services.agent-plan-codex-usage = {
          Unit.Description = "Record the Codex account's quota windows";
          Service = {
            Type = "oneshot";
            Environment = ["PATH=${path}"];
            ExecStart = "${agentPlan} codex-usage";
          };
        };
      };
    }))
  ]);
}
