{
  computerName,
  config,
  cursor-plugins,
  emacs-skills,
  lib,
  mattpocock-skills,
  modern-web-guidance,
  pkgs,
  ...
}:
with lib;
let
  cfg = config.wgn.home.llm;

  pstackSkill = import ./pstack-skill.nix {inherit cursor-plugins pkgs;};

  agentToolsConfig = pkgs.writeText "agent-tools-config.json" (builtins.toJSON {
    plans = {
      inherit (cfg.plans) dir host;
      inherit (cfg.plans.repository) remote;
      repo = cfg.plans.repository.path;
      sshConfig = "${config.xdg.configHome}/${notesSshConfigFile}";
      key = notesKey;
      # The playbooks skill's, which a file of the same name in the
      # repository's templates overrides.
      templates = "${./skills/playbooks/templates}";
    };
    guard = {
      inherit (cfg.guard) credentialPaths excludedCommands;
    };
    delegate =
      {
        inherit (cfg.delegate) agents settings quotaStop commands;
      }
      # The provider agent-review's Codex reviews reach their model
      # through, whose auth command stands in for Codex's login.
      // optionalAttrs ngrokAi {
        codex = {
          model = cfg.ngrokAi.models.review;
          inherit (cfg) contextWindow;
          inherit (cfg.ngrokAi) provider;
        };
      };
    publicText = {
      inherit (cfg) harnessRepos;
    };
    review = {
      inherit (cfg.review) privateModules;
    };
    agentPlans = {
      inherit (cfg.agentPlans) enable claudePage spacePage;
    };
    # Read by agent-spawn (internal/agentspawn), which takes the socket and
    # the programs from here alone, never from a caller.
    agentSpawn =
      if cfg.agentSpawn.enable
      then {
        socket = config.home.sessionVariables.EMACS_SOCKET_NAME;
        inherit (cfg.agentSpawn) emacsclient;
        claude = "${config.home.homeDirectory}/.local/bin/claude";
        codex = "${config.home.homeDirectory}/.local/bin/codex";
      }
      else null;
    # Read by review-watch (internal/reviewwatch).
    reviewWatch =
      if config.wgn.home.review-watch.enable
      then {inherit (config.wgn.home.review-watch) organizations;}
      else null;
    # Server names match mcp.json; local servers need startup diagnostics
    # instead of OAuth authorization when disconnected.
    mcpProxy =
      if config.wgn.home.mcp-proxy.enable
      then {inherit (config.wgn.home.mcp-proxy) url endpoints localServers;}
      else null;
  });

  agentPlan = getExe' cfg.agentTools "agent-plan";

  # The notes repository's deploy key, which only git's ssh reads: every
  # agent is denied it, by the guard and by Claude Code's Read rules for
  # ~/.ssh/id_*, and the sandbox cannot read ~/.ssh at all.
  notesKey = "${config.home.homeDirectory}/.ssh/id_notes_deploy";

  # sops-nix fails every secret when one it is told of is missing from the
  # file, so the key is declared only once the file holds it. The file's
  # top-level keys are not encrypted.
  hasNotesKey = hasInfix "\nnotes-deploy-key:" ("\n" + builtins.readFile config.sops.defaultSopsFile);

  ngrokAi = cfg.gateway == "ngrok-ai";
  # A file of the personal machines' own: .sops.yaml leaves the work Mac
  # out of its recipients, which every other file under secrets/ has.
  ngrokAiSopsFile = ../../../secrets/personal.yaml;
  hasNgrokAiKey = hasInfix "\nngrok-ai-key:" ("\n" + builtins.readFile ngrokAiSopsFile);

  # Its own config, through `ssh -F`, so that nothing in ~/.ssh/config, a
  # shared master or an agent's key among them, applies, and a missing key
  # fails rather than prompts. ~/.ssh/config includes it too, so the
  # operator's own git in the clone reaches github-notes.
  notesSshConfigFile = "agent-tools/notes-ssh-config";
  notesSshConfig = ''
    Host github-notes
        HostName github.com
        User git
        IdentityFile ${notesKey}
        IdentitiesOnly yes
        IdentityAgent none
        ForwardAgent no
        ControlMaster no
        ControlPath none
        BatchMode yes
        ConnectTimeout 10
        StrictHostKeyChecking yes
        UserKnownHostsFile ${pkgs.writeText "github-known-hosts" ''
      github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
    ''}
  '';

  # Where the sync finds git, and ssh: on macOS, the system's.
  syncPath =
    if pkgs.stdenv.hostPlatform.isDarwin
    then "${pkgs.git}/bin:/usr/bin:/bin"
    else "${pkgs.git}/bin:${pkgs.openssh}/bin:/usr/bin:/bin";

  # Initializes and syncs the plans, for activation and both watchers. Its
  # stderr is what the operator sees: the switch's output, launchd's log
  # file, the journal. Without the deploy key, which Darwin's secret
  # loading may not have written yet, it warns and leaves both to the
  # watcher's next run. A failed init still syncs, and then exits with
  # init's status.
  planSyncRunner = pkgs.writeShellScript "agent-plan-sync" ''
    set -euo pipefail
    if [[ -n ${escapeShellArg cfg.plans.repository.remote} && ! -r ${escapeShellArg notesKey} ]]; then
      echo "agent-plan-sync: plans are not synced until the deploy key is readable:" ${escapeShellArg notesKey} >&2
      exit 0
    fi
    status=0
    ${agentPlan} init || {
      status=$?
      echo "agent-plan-sync: agent-plan init failed (exit $status); syncing anyway" >&2
    }
    ${agentPlan} sync "$@" || exit
    exit "$status"
  '';

  # d2 renders a PNG through a Chromium it downloads at run time, after asking
  # on the terminal, which an agent cannot answer and a sandbox cannot
  # download. So a PNG is rendered as SVG, which needs no browser, and
  # converted.
  d2Png = pkgs.writeShellApplication {
    name = "d2";
    runtimeInputs = [pkgs.d2 pkgs.librsvg];
    text = ''
      out="''${*: -1}"
      if [[ $# -lt 2 || "$out" != *.png ]]; then
        exec d2 "$@"
      fi
      tmp="$(mktemp -d)"
      trap 'rm -rf "$tmp"' EXIT
      d2 "''${@:1:$#-1}" "$tmp/diagram.svg"
      rsvg-convert -f png -o "$out" "$tmp/diagram.svg"
    '';
  };
in {
  options.wgn.home.llm = {
    enable = mkEnableOption "Enables the plumbing shared by my coding agents";

    instructions = mkOption {
      type = types.path;
      default = ./AGENTS.md;

      description = ''
        Working agreements every enabled coding agent loads into each session,
        linked to wherever that agent reads its user-level instructions.
        Codex reads ./AGENTS.codex.md after them.
      '';
    };

    gateway = mkOption {
      type = types.enum ["none" "ngrok-ai"];
      default = "none";

      description = ''
        Where every enabled coding agent reaches its models: `none`, through
        each agent's own login; `ngrok-ai`, through the ngrok.ai AI gateway
        on the models in {option}`wgn.home.llm.ngrokAi.models`, for Claude
        Code, its sub-agents and headless reviewers, Codex, and git
        delegate's Codex reviews. The gateway's access key is the sops
        secret `ngrok-ai-key` in secrets/personal.yaml, which this machine
        must be a recipient of; an assertion fails while the file lacks it.
        Each agent runs a command that reads the key, so it is in no
        settings file and no environment.

        Claude Code's and Codex's settings are merged into files they own,
        so setting this back to `none` leaves the gateway's keys there:
        remove from ~/.claude/settings.json the keys `gatewaySettings` in
        modules/home-manager/claude/default.nix sets, and from
        ~/.codex/config.toml those the `codexGateway` activation in
        modules/home-manager/codex/default.nix sets.
      '';
    };

    contextWindow = mkOption {
      type = types.ints.between 100000 1000000;
      default = 200000;
      description = ''
        The requested automatic-compaction window, in tokens, for every
        Claude Code session, including subscription sessions and headless
        reviewers. Claude Code caps it at the model's context window and
        compacts as the context nears this size. Through the ngrok.ai
        gateway, it also supplies the assumed context window for model IDs
        Claude Code does not recognize and for Codex and its reviewers.
      '';
    };

    ngrokAi = {
      models = {
        primary = mkOption {
          type = types.str;
          default = "deepseek-v4-pro";
          description = "The ngrok.ai model behind Claude Code's `opus`, `sonnet` and `fable` aliases, and interactive Codex's model.";
        };

        fast = mkOption {
          type = types.str;
          default = "deepseek-v4-flash";
          description = "The ngrok.ai model behind Claude Code's `haiku` alias and background work, and the candidate for Codex's routine subagents.";
        };

        review = mkOption {
          type = types.str;
          default = "xiaomi/mimo-v2.6-pro";
          description = ''
            The ngrok.ai model of the second opinion, of a model family other
            than {option}`primary`'s: agent-review's Codex review, Codex's
            `/review`, and the adversarial-reviewer sub-agent.
          '';
        };
      };

      baseURL = mkOption {
        type = types.str;
        readOnly = true;
        internal = true;
        default = "https://gateway.ngrok.ai";
        description = "The gateway's address, under which `/v1` serves the Anthropic Messages and OpenAI Responses APIs.";
      };

      keyCommand = mkOption {
        type = types.listOf types.str;
        readOnly = true;
        internal = true;
        default = ["${pkgs.coreutils}/bin/cat" config.sops.secrets.ngrok-ai-key.path];
        defaultText = literalExpression ''["''${pkgs.coreutils}/bin/cat" config.sops.secrets.ngrok-ai-key.path]'';
        description = "The command, and its arguments, that prints the gateway's access key and nothing else.";
      };

      provider = mkOption {
        type = types.attrs;
        readOnly = true;
        internal = true;
        default = {
          id = "ngrok-ai";
          name = "ngrok.ai";
          baseURL = "${cfg.ngrokAi.baseURL}/v1";
          authCommand = head cfg.ngrokAi.keyCommand;
          authArgs = tail cfg.ngrokAi.keyCommand;
        };
        defaultText = literalExpression ''{ id = "ngrok-ai"; name = "ngrok.ai"; baseURL = "''${baseURL}/v1"; authCommand = head keyCommand; authArgs = tail keyCommand; }'';
        description = ''
          The gateway as an OpenAI Responses provider, for Codex: its id in
          `model_providers`, its name, its base URL, and the command, with
          its arguments, that prints the key as the bearer token. Codex's
          config.toml and agent-review's Codex runs both take it from here.
        '';
      };
    };

    harnessRepos = mkOption {
      type = types.listOf types.str;
      default = ["wesnel/nix-config" "wesnel/emacs-config"];

      description = ''
        The GitHub repositories, by `owner/name`, that the agents' harness
        itself lives in, matched against a checkout's remotes. Text bound for
        GitHub from one of them may name the harness's tools and state
        directories; from any other repository, it is checked in full.
      '';
    };

    agentSpawn = {
      enable = mkEnableOption ''
        agent-spawn, with which a Claude Code or Codex session starts another
        in a terminal buffer of this host's Emacs server: each calls
        agent-ops' agent_spawn tool without asking, and the agent-spawn
        skill is installed.
        Enable it only where an Emacs daemon runs whose socket
        EMACS_SOCKET_NAME names, as emacs-config's module sets it'';

      emacsclient = mkOption {
        type = types.strMatching "/.*";

        description = ''
          Absolute path of the emacsclient agent-spawn runs, the daemon's own
          Emacs's: from the caller's PATH, a sandboxed agent could have put
          another program in its place.
        '';
      };
    };

    # Read by plan-dash from agentPlans in agent-tools/config.json, which is
    # read-only and guarded, so no session can point publication elsewhere.
    agentPlans = {
      enable = mkEnableOption "refreshing the configured Space plan mirror on macOS";

      claudePage = mkOption {
        type = types.nullOr (types.strMatching "https://claude\\.ai/(code/)?artifact/[A-Za-z0-9-]{1,100}");
        default = null;

        description = ''
          The aggregate Agent plans artifact URL. A working Claude session
          publishes it through the plan-mirrors skill after taking a claim.
          The operator creates the artifact, configures its URL and activates
          before a session publishes aggregate updates.
        '';
      };

      spacePage = mkOption {
        type = types.nullOr (types.strMatching "[A-Za-z0-9_-]{1,256}");
        default = null;

        description = ''
          The aggregate Agent plans Space page ID. The macOS refresh worker
          updates its visualization block without starting a model turn.
          The operator creates the page, configures its ID and activates.
          Unset, refresh publishes nothing. Requires Codex signed in with
          the Space plugin connected on the host running refresh.
        '';
      };
    };

    plans = {
      dir = mkOption {
        type = types.str;
        default = "${cfg.plans.repository.path}/agents/plans";

        description = ''
          Where `agent-plan` keeps every host's plans, side by side, each
          file named for its host. Org agenda files and refile targets must
          not include it.
        '';
      };

      host = mkOption {
        type = types.str;
        default = computerName;

        description = ''
          This machine's name in its plans' file names. It holds no dot,
          which separates the parts of those names.
        '';
      };

      repository = {
        path = mkOption {
          type = types.str;
          default = "${config.home.homeDirectory}/git/github.com/wesnel/notes";

          description = ''
            The git repository {option}`dir` is in, which activation clones
            when it is missing and the watcher syncs whenever a plan
            changes: a launchd agent on macOS, a systemd path unit on Linux.
          '';
        };

        remote = mkOption {
          type = types.str;
          default = "git@github-notes:wesnel/notes.git";

          description = ''
            The repository's origin. `github-notes` is a host of the ssh
            config the sync alone uses, with the `notes-deploy-key` secret
            as its only key.
          '';
        };

        key = mkOption {
          type = types.str;
          readOnly = true;
          default = notesKey;

          description = ''
            Where the deploy key is installed, once secrets/wgn.yaml holds
            `notes-deploy-key`. Every sandbox that can reach it denies it.
          '';
        };
      };
    };

    review.privateModules = mkOption {
      type = types.listOf types.str;
      default = ["github.com/ngrok/*" "github.com/ngrok-private/*" "go.ngrok.com/*"];

      description = ''
        Go module path patterns, as GOPRIVATE's, that the upgrade review
        (`agent-review --reviewer upgrade`) never asks the public module
        proxy for, beside those GOPRIVATE, GONOPROXY and GONOSUMDB name. It
        reads them from a local clone or through the gh login's GitHub API
        alone, and raises a pin it cannot read as unread. Setting GOPRIVATE
        for these instead would have go fetch them over SSH, which waits on
        the hardware key. Matched as github.com/OWNER/REPO, they also name
        the private GitHub repositories it may read, for the operator's own
        change alone (a range, or a pull request whose author is the gh
        login's user): any other repository, and for anyone else's pull
        request every repository, is read only where GitHub says it is
        public.
      '';
    };

    guard.excludedCommands = mkOption {
      type = types.listOf types.str;
      default = [];
      internal = true;

      description = ''
        The command patterns Claude Code's sandbox runs outside it, which
        the Claude Code module sets to its `sandbox.excludedCommands`. The
        guard refuses a Claude Code command line that names one anywhere
        but as the whole line, where it may run sandboxed and fail.
      '';
    };

    guard.credentialPaths = mkOption {
      type = types.listOf types.str;

      description = ''
        Absolute path prefixes of credentials, which stay out of every
        session: the guard denies a shell command or file tool naming a path
        that starts with one, in Claude Code and Codex alike; Claude Code's
        `Read` is denied them through `permissions.deny`; and the host
        sandbox denies its commands reading them. A prefix matches a file or
        directory of any name it starts, as `~/.ssh/id_` does every private
        key, and one ending in `/` only that directory and what it holds.
        The guard matches one holding a glob against a path and each of its
        parents. The sandbox takes each as a whole path, so a prefix that
        names no file, as `~/.ssh/id_`, must lie in a directory
        {option}`wgn.home.llm.sandbox.deniedReads` hides whole, which then
        leaves the prefix out.
      '';

      default = let
        home = config.home.homeDirectory;
        proxy = config.wgn.home.mcp-proxy;
      in
        [
          "${home}/.ssh/id_"
          "${home}/.gnupg/private-keys"
          "${home}/.config/gh/"
          # Agents' logins: Codex's, and Claude Code's on Linux.
          "${home}/.codex/auth.json"
          "${home}/.claude/.credentials.json"
          proxy.tokenFile
          proxy.oauthDir
          "${home}/.config/sops/"
          "${home}/.config/sops-nix/key.txt"
          "${home}/.config/ngrok"
          "${home}/.config/op/"
          "${home}/.lima/_config"
          "${home}/.aws/"
          "${home}/.docker/config.json"
          "${home}/.netrc"
          "${home}/.authinfo"
          "${home}/.authinfo.gpg"
          "${home}/.npmrc"
          "${home}/.cargo/credentials"
          "${home}/.cargo/credentials.toml"
        ]
        # The secret's link, besides where it resolves to below.
        ++ optional ngrokAi config.sops.secrets.ngrok-ai-key.path
        # The managed Lima VM's home: its SSH key and the broker CA's key.
        ++ optional proxy.limaDev.enable proxy.limaDev.home
        ++ optional proxy.limaDebug.enable proxy.limaDebug.home
        # sops-nix decrypts into the per-user temporary directory on macOS
        # and /run/user on Linux; ~/.config/sops-nix/secrets links there.
        # The sandbox matches the path a link resolves to. On macOS, denying
        # the link's own directory would also hide the git.inc template git
        # includes; on Linux git reads a copy (modules/home-manager/git).
        ++ optionals pkgs.stdenv.hostPlatform.isDarwin [
          "${home}/Library/Application Support/ngrok"
          "/private/var/folders/*/*/T/secrets.d"
        ]
        ++ optional pkgs.stdenv.hostPlatform.isLinux "/run/user/*/secrets.d";
    };

    # The headless reviewers' definitions and settings, which the Claude Code
    # module builds from its agent files and host sandbox, written into
    # agent-tools' config for agent-review.
    delegate = {
      agents = mkOption {
        type = types.nullOr types.str;
        default = null;
        internal = true;
        description = "The store path of the reviewers' `--agents` file, review-agents.json.";
      };

      settings = mkOption {
        type = types.nullOr types.str;
        default = null;
        internal = true;
        description = "The store path of the reviewers' only settings file, reviewer-settings.json.";
      };

      quotaStop = mkOption {
        type = types.nullOr (types.ints.between 1 100);
        default = null;
        internal = true;
        description = ''
          The quota stop's threshold, {option}`wgn.home.claude.quotaStop`:
          the reviewers carry no hooks, so agent-review applies the stop
          itself before starting a Claude reviewer.
        '';
      };

      commands = mkOption {
        type = types.listOf (types.strMatching "[^,()*]*[^,()* ][^,()*]*");
        default = ["git" "go test" "mise exec -- go test"];
        description = ''
          The commands agent-review's headless Claude reviewers, but the
          walkthrough, may run with any arguments in their own checkout of
          the change, beside each clone's `reviewerCommands`. Each runs the
          reviewed commits' code, inside the reviewers' sandbox and network
          allow list; none may hold a comma, a parenthesis or an asterisk.
        '';
      };
    };

    agentTools = mkOption {
      type = types.package;
      readOnly = true;

      description = ''
        agent-tools built with `guard.credentialPaths`, which its guard
        falls back on where its config is absent, as in a sandbox guest,
        whose home differs: a path under home is kept as `~/…`; and with
        the XDG config and state directories, which it then takes from the
        build rather than from a command's environment. Use it, not
        `pkgs.agent-tools`, for every program agents or hooks run.
      '';

      default = let
        home = config.home.homeDirectory;
        homeRelative = p:
          if hasPrefix "${home}/" p
          then "~/${removePrefix "${home}/" p}"
          else p;
      in
        pkgs.agent-tools.override {
          credentialPaths = map homeRelative cfg.guard.credentialPaths;
          configHome = config.xdg.configHome;
          stateHome = config.xdg.stateHome;
        };
    };

    # The sandboxes around Claude Code's and Codex's commands take these
    # lists from here.
    sandbox = {
      deniedReads = mkOption {
        type = types.listOf types.str;
        readOnly = true;

        description = ''
          Paths no sandboxed command may read: credentials, where agent
          sockets live, and what would let a command act as the operator
          elsewhere. Each is absolute or starts `~/`, and one holding a glob
          matches as Claude Code's sandbox matches it. A path in
          {option}`wgn.home.llm.sandbox.allowedReads` stays readable in
          Claude Code; Codex cannot carve a read out of a deny, so it leaves
          out a path holding one.
        '';

        default = let
          home = config.home.homeDirectory;
          proxy = config.wgn.home.mcp-proxy;
          # Hidden whole, with everything under them.
          directories =
            ["${home}/.config/gh" "${home}/.gnupg" "${home}/.ssh" "${config.xdg.stateHome}/agent-tools/git-authorizations"]
            # gh keeps its token in the login keychain, which a sandboxed
            # command can otherwise read.
            ++ optional pkgs.stdenv.hostPlatform.isDarwin "${home}/Library/Keychains"
            ++ optional pkgs.stdenv.hostPlatform.isLinux "/run/user"
            ++ optionals proxy.enable [proxy.stateDir proxy.oauthDir];
          # The credential list, as the sandbox takes paths: no trailing
          # `/`, and none that is or is under a directory above, such as the
          # `~/.ssh/id_` prefix, which names no file.
          hidden = p: any (d: p == d || hasPrefix "${d}/" p) directories;
          credentials = filter (p: !hidden p) (map (removeSuffix "/") cfg.guard.credentialPaths);
        in
          directories
          ++ credentials
          # The guard refuses a .env file by its name; the sandbox needs
          # these patterns.
          ++ [
            "~/git/**/.env"
            "~/git/**/.env.*"
            "${cfg.sandbox.worktrees}/**/.env"
            "${cfg.sandbox.worktrees}/**/.env.*"
          ]
          # Browser profiles and 1Password.
          ++ optionals pkgs.stdenv.hostPlatform.isDarwin [
            "~/Library/Application Support/Google/Chrome"
            "~/Library/Application Support/BraveSoftware"
            "~/Library/Application Support/Firefox"
            "~/Library/Safari"
            "~/Library/Containers/com.apple.Safari"
            "~/Library/Application Support/zen"
            "~/Library/Application Support/1Password"
            "~/Library/Group Containers/2BUA8C4S2C.com.1password"
          ]
          ++ [
            "~/.config/google-chrome"
            "~/.config/chromium"
            "~/.mozilla"
            "~/.zen"
            "~/.config/zen"
            "~/.var/app/app.zen_browser.zen"
            "~/.config/1Password"
            # Shell histories.
            "~/.local/share/fish/fish_history"
            "~/.zsh_history"
            "~/.zsh_sessions"
            "~/.bash_history"
            # Only the watcher's sync pushes plans.
            cfg.plans.repository.key
          ];
      };

      allowedReads = mkOption {
        type = types.listOf types.str;
        readOnly = true;

        description = ''
          Paths under {option}`wgn.home.llm.sandbox.deniedReads` that
          sandboxed commands may still read. On macOS git reads the user's
          name and email through an include of the `git.inc` template on
          every run, and dies on an include it cannot read. On Linux it
          reads a copy outside /run/user (`modules/home-manager/git`), so
          /run/user stays denied whole.
        '';

        default = optional (pkgs.stdenv.hostPlatform.isDarwin && config.sops.templates ? "git.inc") "/private/var/folders/*/*/T/secrets.d/*/rendered/git.inc";
      };

      worktrees = mkOption {
        type = types.str;
        readOnly = true;
        default = "~/.claude/worktrees";

        description = ''
          A directory every harness's sandbox lets its commands write, with
          its `.env` files denied to reads, for the task worktrees made here
          before `git task-worktree` moved them to
          `<main checkout>/.claude/worktrees/<branch>`; it stays while a
          plan names a worktree under it. The new place is written through
          the sandbox's grant of the session's working directory, not
          through this option: no one value here can name a directory in
          every repository, since Linux's sandbox skips globs in write lists.
        '';
      };

      toolCaches = mkOption {
        type = types.listOf types.str;
        readOnly = true;

        description = ''
          The caches of Go, golangci-lint, Nix and uv where they are by
          default, which every sandbox lets its commands write. Nothing on
          PATH (~/go/bin among it) belongs here, nor anything a program
          outside the sandbox loads code or configuration from, but these
          caches themselves: code a sandboxed command writes to Go's
          module or build cache is compiled or linked by a later `go`
          build outside the sandbox, unchecked, and only `go mod verify`
          notices a changed module.
        '';

        # Never mise's or buf's caches: mise runs the program a cached
        # bin_paths entry names, and buf loads native code from its Wasm
        # runtime cache, for commands outside the sandbox too.
        default =
          ["~/go/pkg"]
          ++ (
            if pkgs.stdenv.hostPlatform.isDarwin
            then ["~/Library/Caches/go-build" "~/Library/Caches/golangci-lint"]
            else ["~/.cache/go-build" "~/.cache/golangci-lint"]
          )
          ++ ["~/.cache/nix" "~/.cache/uv"];
      };

      writableRoots = mkOption {
        type = types.listOf (types.strMatching "/.*");
        default = [];

        description = ''
          Absolute directories besides the workspace and the tool caches
          that Codex's and Claude Code's sandboxes let their commands
          write, each a place a session hands files to a program outside
          the sandbox, which checks what it takes from there: the managed
          Lima VM's outbox. Nothing on PATH and nothing a program outside
          the sandbox loads code or configuration from belongs here. An
          assertion refuses a root, compared as written, that has a `.` or
          `..` component or a trailing slash; that starts with, or holds a
          path starting with, an entry of
          {option}`wgn.home.llm.guard.credentialPaths`; or that is, is
          under or holds an entry of
          {option}`wgn.home.llm.sandbox.deniedReads`. Each entry is read
          with `~/` as the home directory, and one with a glob as its
          literal part before the first `*`, `?` or `[`, which it compares
          as a credential path's.
        '';
      };

      deniedEnvVars = mkOption {
        type = types.listOf types.str;
        readOnly = true;

        description = ''
          Variables taken out of the environment sandboxed commands inherit
          from the agent. Only these are taken out, so every credential a
          module puts in the environment belongs here.
        '';

        default = [
          "GH_TOKEN"
          "GITHUB_TOKEN"
          "SSH_AUTH_SOCK"
          "KEYID"
          "NGROK_AUTHTOKEN"
          "NGROK_AUTHTOKEN_PROD"
          "NGROK_AI_KEY"
          "MCP_PROXY_TOKEN"
          "OPENAI_API_KEY"
          "ANTHROPIC_API_KEY"
          "CLAUDE_CODE_MESSAGING_TOKEN"
        ];
      };

      allowedDomains = mkOption {
        type = types.listOf types.str;
        readOnly = true;

        description = ''
          Hosts every sandbox's commands may reach, for fetching
          dependencies when building and testing. Commands can send anything
          they can read to these hosts, including uploading to GitHub with
          credentials available in the workspace or command output. The
          managed Lima VM's guest (`wgn.home.mcp-proxy.limaDev`) reaches
          them too, through its CONNECT relay; an entry the relay's policy
          refuses as a host name or `*.` pattern stops lima-mcp from
          starting.
        '';

        default = [
          "github.com"
          "*.github.com"
          "*.githubusercontent.com"
          "git.sr.ht"
          "cache.nixos.org"
          "channels.nixos.org"
          "vuln.go.dev"
          "proxy.golang.org"
          "sum.golang.org"
          "storage.googleapis.com"
          "registry.npmjs.org"
          "pypi.org"
          "files.pythonhosted.org"
          "repo1.maven.org"
          "repo.maven.apache.org"
          "plugins.gradle.org"
          "plugins-artifacts.gradle.org"
          "rubygems.org"
          "api.nuget.org"
          "repo.packagist.org"
          "repo.hex.pm"
          "formulae.brew.sh"
          "ghcr.io"
          "crates.io"
          "index.crates.io"
          "static.crates.io"
          # `mise --version` and `mise exec` look up versions here.
          "mise.jdx.dev"
          "mise-versions.jdx.dev"
          # The ngrok CLI's MCP setup connects here.
          "mcp.ngrok.com"
        ];
      };

      allowedSockets = mkOption {
        # macOS links /var, /tmp and /etc into /private, and the sandbox
        # never matches a path through the link.
        type =
          types.listOf (types.addCheck (types.strMatching "/.*") (p: !(any (d: hasPrefix d p) ["/var/" "/tmp/" "/etc/"]))
            // {description = "absolute path not under /var, /tmp or /etc";});
        default = [];

        description = ''
          macOS only. The Unix sockets the host sandboxes' commands, Claude
          Code's and Codex's, may connect to: the nix daemon's, which this
          module adds, and whatever a machine adds. Linux's sandbox cannot
          allow one socket, so it ignores this list. Claude Code's headless
          reviewers, which agent-review starts, get none; Codex's role
          agents run in the session's profile and get them all. Each is the
          path the socket resolves to, which the
          sandbox matches (/private/var, not /var), and a command that
          reaches it can do whatever the service behind it does for a
          caller without credentials, so a comment beside each entry, where
          it is added, says what that is.
        '';
      };
    };

    prLoop = {
      enable = mkEnableOption ''
        the `agent-pr` command's config and the `review-loop` skill, through
        which a review loop pushes, replies and requests reviews on GitHub.
        It runs outside the sandbox with the `gh` login, so its policy
        guards an agent that forgets a rule but does not stop one that runs
        `gh` itself
      '';

      bots = mkOption {
        type = types.attrsOf (pkgs.formats.json {}).type;

        description = ''
          Review bots the loop requests, waits for and answers, by name.

          - `login`: regex matching the bot's GitHub login
          - `request`: `{ reviewer = "@login"; }` to request it as a
            reviewer, or `{ comment = "..."; }` to post a top-level trigger
            comment, which the loop deletes once superseded
          - `verdicts` (optional): verdict name to text found in the bot's
            review body or result comment
          - `resultComments` (optional): for a bot asked by comment, texts
            that mark a top-level comment as its review: the bot has
            reviewed the head when, after the trigger, it posts a comment
            that links the head's commit (`/commit/SHA`) and holds one of
            them
          - `resolvesOwnThreads` (optional): the bot resolves its threads
            itself when it re-reviews, so the loop leaves fixed ones to it
          - `repos` (optional): `owner/name` globs it is limited to
        '';

        default = {
          copilot = {
            login = "^copilot";
            request.reviewer = "@copilot";
            verdicts = {
              approval = "Approval recommended";
              changes = "Changes recommended";
              closer-look = "Needs a closer look";
              error = "encountered an error";
            };
          };

          # Reviews once on its own when a PR opens or leaves draft, and never
          # on push. A bare @-mention gets a chat reply rather than a review.
          # It may answer the trigger with a top-level comment and no review:
          # its summary comment when its first review finds nothing, or a
          # comment linking the commit once a later review has finished. It
          # also edits its summary comment to link each new head after a
          # push, reviewed or not, so the edit is not a result.
          qodo = {
            login = "^qodo-code-review";
            request.comment = "/agentic_review";
            resultComments = [
              "Great, no issues found!"
              "was updated up to the latest commit"
            ];
            verdicts.approval = "Great, no issues found!";
            resolvesOwnThreads = true;
          };
        };
      };
    };

    skills = mkOption {
      type = with types;
        attrsOf (
          coercedTo (either path lines)
          (content:
            if isPath content
            then {source = content;}
            else {text = content;})
          (submodule {
            options = {
              source = mkOption {
                type = nullOr path;
                default = null;

                description = ''
                  File linked in as the skill's SKILL.md, or the skill's
                  whole directory when the skill keeps scripts or Emacs Lisp
                  beside it. Mutually exclusive with {option}`text`.
                '';
              };

              text = mkOption {
                type = nullOr lines;
                default = null;

                description = ''
                  Skill written verbatim. Mutually exclusive with
                  {option}`source`.
                '';
              };
            };
          })
        );

      description = ''
        Skills offered to every enabled coding agent. A path is linked into
        the agent's skill directory; a string is written there verbatim.
      '';

      default =
        # Whole directories: most of these load Emacs Lisp or run a script
        # that sits beside their SKILL.md. d2 and github-activity run only
        # when invoked by name.
        genAttrs [
          "d2"
          "describe"
          "dired"
          "file-links"
          "github-activity"
          "highlight"
          "open"
          "select"
        ] (name: {source = "${emacs-skills}/skills/${name}";})
        // optionalAttrs pkgs.stdenv.hostPlatform.isDarwin {
          trash = ./skills/trash/SKILL.md;
        }
        // optionalAttrs cfg.agentSpawn.enable {
          agent-spawn = ./skills/agent-spawn/SKILL.md;
        }
        // {
          # emacs-skills' name, so the habit and trigger keep working, for
          # checks a sandboxed command can run: no daemon is reachable.
          emacsclient = ./skills/emacsclient/SKILL.md;
          signing-pass = ./skills/signing-pass/SKILL.md;
          tests-that-can-fail = ./skills/tests-that-can-fail/SKILL.md;
          pull-requests = ./skills/pull-requests/SKILL.md;
          docs-and-comments = ./skills/docs-and-comments/SKILL.md;
          design = ./skills/design/SKILL.md;
          restack-branches = ./skills/restack-branches/SKILL.md;
          review-change = ./skills/review-change/SKILL.md;
          plan-work = ./skills/plan-work/SKILL.md;
          plan-mirrors = ./skills/plan-mirrors/SKILL.md;
          questions = ./skills/questions/SKILL.md;
          coordinate-subagents = ./skills/coordinate-subagents/SKILL.md;
          diagnose-failure = ./skills/diagnose-failure;
          retro = ./skills/retro/SKILL.md;
          brag = ./skills/brag/SKILL.md;
          # A directory, so the agent reading it can read the templates
          # plans.templates gives agent-plan.
          playbooks = ./skills/playbooks;
          # A directory for agents/openai.yaml, which keeps Codex from
          # invoking it unasked, as disable-model-invocation does in Claude
          # Code.
          grill = ./skills/grill;
          # The same: the operator runs it by name.
          demo-digest = ./skills/demo-digest;

          # Linked as published, with the repository's MIT licence beside
          # it: the licence requires its notice in every copy.
          writing-for-agents.source = pkgs.runCommandLocal "writing-for-agents" {} ''
            cp -R ${mattpocock-skills}/skills/productivity/writing-for-agents $out
            chmod u+w $out
            cp ${mattpocock-skills}/LICENSE $out/LICENSE
          '';

          modern-web-guidance.source = pkgs.runCommandLocal "modern-web-guidance-skill" {} ''
            cp -R ${modern-web-guidance}/skills/modern-web-guidance $out
            chmod u+w $out $out/SKILL.md
            cp ${modern-web-guidance}/LICENSE $out/LICENSE
            substituteInPlace $out/SKILL.md \
              --replace-fail ${escapeShellArg "- **Runner & Permissions**: Prefer `pnpx` over `npx` if `pnpm` is available (`pnpx` does not use `-y`); on Windows, use `npx.cmd`. When requesting tool permissions, allowlist `npx -y modern-web-guidance@latest *` (or `pnpx modern-web-guidance@latest *`) specifically, never bare `npx *` or `pnpx *`."} \
                ${escapeShellArg "- **Runner**: Use the npx commands above, including their environment assignments: they keep the cache in the session's writable temporary directory and avoid reading user npm credentials. Do not substitute pnpx."} \
              --replace-fail ${escapeShellArg "- **Sandboxes & Network**: Fetching `modern-web-guidance` requires outbound network access. In sandboxed or approval-gated environments (e.g., Codex, Claude Code), **proactively request approval/allowlisting with network access BEFORE the first execution** to avoid timeouts, and set `NPM_CONFIG_CACHE=/tmp/npm-cache` if `~/.npm` is read-only."} \
                ${escapeShellArg "- **Sandboxes & Network**: Fetching modern-web-guidance requires outbound network access. Use the existing sandbox permissions; if a command is blocked, follow the harness's approval process."} \
              --replace-fail 'npx -y modern-web-guidance@latest' 'mwg_cache="$(mktemp -d "''${TMPDIR:-/tmp}/modern-web-guidance.XXXXXXXX")" && env DISABLE_TELEMETRY=1 NPM_CONFIG_USERCONFIG=/dev/null NPM_CONFIG_CACHE="$mwg_cache" npx -y modern-web-guidance@latest' \
              --replace-fail ${escapeShellArg "- **Offline**: If the command hangs due to being offline, retry with `npx --offline …`."} \
                ${escapeShellArg "- **Offline**: Each command uses a fresh private cache and needs network access. If offline, report that guidance retrieval is unavailable."}
            printf '\nNix integration: npm commands disable telemetry, use a fresh private temporary cache and no user npm configuration; permission instructions follow the host sandbox.\n' >> $out/SKILL.md
          '';

          # Offline: its script gets TLC and Java from Nix rather than
          # installing them with mise, and its charts render with the
          # overlay's Pele rather than one installed from npm; its SKILL.md
          # says so. Its Lean 4 mode has no Lean from Nix and still falls
          # back to mise for one; its SKILL.md tells agents not to run a
          # proof then, without naming mise. Agents may invoke it on
          # their own, so that the verify skills
          # create-formal-verification-skill writes can hand it TLC
          # results. Each replaced text is quoted in full, so the build
          # fails when pstack changes it, or names a Pele other than the
          # overlay's.
          #
          # TLA2TOOLS is tlaplus's fetched jar rather than its installed
          # one, whose wrappers would bring a Java 8 that statechart cannot
          # run on, and the build fails unless it is the jar statechart pins.
          statechart.source = let
            pele = "${pkgs.pele}/lib/node_modules/pele";
            tlc = builtins.convertHash {
              hash = pkgs.tlaplus.src.outputHash;
              hashAlgo = "sha256";
              toHashFormat = "base16";
            };
          in
            pstackSkill "statechart" ''
              grep -qF 'checksum=sha256:${tlc}' scripts/run.ts || {
                echo "statechart pins a TLC other than tlaplus ${pkgs.tlaplus.version}'s" >&2
                exit 1
              }
              wrapProgram $out/scripts/statechart \
                --prefix PATH : ${makeBinPath [pkgs.nodejs]} \
                --set-default TLA2TOOLS ${pkgs.tlaplus.src} \
                --set-default JAVA ${pkgs.jre_headless}/bin/java
              substituteInPlace references/render.md \
                --replace-fail ${escapeShellArg "Install the npm package `pele@${pkgs.pele.version}` once outside the repo."} \
                  ${escapeShellArg "Pele ${pkgs.pele.version} is installed: write the render as an ES module that imports `render` from `file://${pele}/dist/pele.js`, and run it with `${pkgs.nodejs}/bin/node`. Do not install Pele from npm."} \
                --replace-fail ${escapeShellArg "See the [Pele API](https://pele.run/api)."} \
                  ${escapeShellArg "Pele's options are declared in `${pele}/dist/types.d.ts` and its errors in `${pele}/dist/errors.d.ts`."} \
                --replace-fail ${escapeShellArg "as listed in the [Pele theming reference](https://pele.run/theming)."} \
                  ${escapeShellArg "as the Theme section of `${pele}/README.md` lists."}
              substituteInPlace SKILL.md \
                --replace-fail ${escapeShellArg "disable-model-invocation: true\n"} "" \
                --replace-fail ${escapeShellArg "`scripts/statechart` runs `scripts/statechart.ts` with Node 22.18 to 22.x, Node 23.6 or later, Bun 1.1.5 or later, or Deno 2.0 or later. On native Windows, run `node --disable-warning=ExperimentalWarning <skill dir>/scripts/statechart.ts` with Node 22.18 to 22.x, or Node 23.6 or later."} \
                  ${escapeShellArg "Run `scripts/statechart`, not `scripts/statechart.ts`: it brings its own Node, TLC and Java."} \
                --replace-fail ${escapeShellArg "The first TLA+ run installs TLC and Java with mise and needs network access."} \
                  ${escapeShellArg "TLA+ runs need no network."} \
                --replace-fail ${escapeShellArg "from the package root, then a pinned `mise` `http:lean` install for `v4.34.1`."} \
                  ${escapeShellArg "from the package root. When neither gives one, do not run a Lean 4 proof, since the script may then download Lean, which needs the network; say that Lean is missing."}
            '';
        }
        // genAttrs [
          "create-formal-verification-skill"
          "maintain-formal-verification-skill"
        ] (name: {source = pstackSkill name "";})
        // optionalAttrs cfg.prLoop.enable {
          review-loop = ./skills/review-loop/SKILL.md;
        }
        // import ./principles.nix;
    };
  };

  config = mkIf cfg.enable {
    # The nix daemon's socket, so nix runs in the sandbox. Its client
    # evaluates inside the sandbox, but every build, including one an
    # evaluation imports from, runs in the daemon outside it: on macOS
    # without a sandbox of its own and with the network, so a command that
    # can define a derivation can reach any host.
    wgn.home.llm.sandbox.allowedSockets = optional pkgs.stdenv.hostPlatform.isDarwin "/nix/var/nix/daemon-socket/socket";

    # Read by `agent-pr` where it runs.
    xdg.configFile."pr-loop/config.json" = mkIf cfg.prLoop.enable {
      text = builtins.toJSON {inherit (cfg.prLoop) bots;};
    };

    # Read by `agent-plan`, `agent-review`, agent-pr's public-text check and
    # the guard, which keeps each plan's log append-only.
    xdg.configFile."agent-tools/config.json".source = agentToolsConfig;

    xdg.configFile.${notesSshConfigFile}.text = notesSshConfig;

    # Takes effect only where programs.ssh is enabled, as it writes
    # ~/.ssh/config.
    programs.ssh.includes = ["${config.xdg.configHome}/${notesSshConfigFile}"];

    sops.secrets = mkMerge [
      (mkIf hasNotesKey {
        notes-deploy-key.path = notesKey;
      })
      # Read by the agents' key command, wgn.home.llm.ngrokAi.keyCommand.
      (mkIf ngrokAi {
        ngrok-ai-key.sopsFile = ngrokAiSopsFile;
      })
    ];

    assertions =
      [
        {
          assertion = ngrokAi -> hasNgrokAiKey;
          message = "wgn.home.llm.gateway is ngrok-ai, but secrets/personal.yaml holds no ngrok-ai-key, which sops-nix would fail every secret for.";
        }
        {
          assertion = cfg.agentSpawn.enable -> hasPrefix "/" (config.home.sessionVariables.EMACS_SOCKET_NAME or "");
          message = "wgn.home.llm.agentSpawn is enabled, but home.sessionVariables.EMACS_SOCKET_NAME names no absolute socket for agent-spawn to reach; enable emacs-config's module, which sets it.";
        }
      ]
      # A writable root in, or holding, a credential path or a path the
      # sandbox hides would let a session write a credential. Each entry
      # is read with ~/ as the home directory, and one with a glob as its
      # literal part before the first *, ? or [, which every match starts
      # with. A credential path, and a glob, matches every name it starts;
      # a denied read without a glob is a whole path. A root with a . or ..
      # component or a trailing slash is refused, since it is compared as
      # written, not as the sandboxes resolve it.
      ++ map (root: let
        expand = p:
          if hasPrefix "~/" p
          then "${config.home.homeDirectory}/${removePrefix "~/" p}"
          else p;
        literal = p: head (builtins.split "[*?[]" (expand p));
        holds = p: hasPrefix "${root}/" p;
        starts = p: hasPrefix p root || holds p;
        whole = p: root == p || hasPrefix "${p}/" root || holds p;
        plain = !hasSuffix "/" root && !any (c: c == "." || c == "..") (splitString "/" root);
      in {
        assertion =
          plain
          && !any (p: starts (literal p)) cfg.guard.credentialPaths
          && !any (p:
            if literal p != expand p
            then starts (literal p)
            else whole (expand p))
          cfg.sandbox.deniedReads;
        message = "wgn.home.llm.sandbox.writableRoots: ${root} is not written plainly (a . or .. component, or a trailing slash), or is in, or holds, a path of wgn.home.llm.guard.credentialPaths or sandbox.deniedReads";
      })
      cfg.sandbox.writableRoots;

    # Linux's sandbox cannot bind a write grant whose path does not exist,
    # so the grant does nothing and go, for one, cannot write its caches.
    # Each directory the sandboxes let commands write is made here, outside
    # them, and left as it is where it exists; one that still is not a
    # directory, a file being in its place, fails the switch, named. Only
    # paths under the home directory are made, written with $HOME, which
    # the sandbox-write-paths check replaces with a home of its own; a
    # writable root elsewhere is left to whatever owns it.
    home.activation.sandboxWritePaths = let
      home = config.home.homeDirectory;
      # A path relative to the home directory, or null outside it.
      relative = p:
        if hasPrefix "~/" p
        then removePrefix "~/" p
        else if hasPrefix "${home}/" p
        then removePrefix "${home}/" p
        else null;
      paths = filter (p: p != null) (map relative (cfg.sandbox.toolCaches ++ [cfg.sandbox.worktrees] ++ cfg.sandbox.writableRoots));
      shellPath = p: ''"$HOME"/${escapeShellArg p}'';
    in
      hm.dag.entryAfter ["writeBoundary"] ''
        sandboxMissing=()
        for sandboxPath in ${concatMapStringsSep " " shellPath paths}; do
          [[ -d $sandboxPath ]] || run mkdir -p -- "$sandboxPath" || true
          [[ -v DRY_RUN || -d $sandboxPath ]] || sandboxMissing+=("$sandboxPath")
        done
        if (( ''${#sandboxMissing[@]} )); then
          for sandboxPath in "''${sandboxMissing[@]}"; do
            errorEcho "A path the sandbox lets commands write does not exist: $sandboxPath"
          done
          exit 1
        fi
        unset sandboxMissing sandboxPath
      '';

    # A sandboxed session may write the plans directory and nothing around
    # it, and Linux's sandbox skips a grant whose path does not exist, so
    # the repository is cloned and the directory made here, outside any
    # sandbox. Neither step fails the switch: a failure is a warning, and
    # the watcher retries initialization and sync. Each is bounded
    # by agent-plan's own timeouts. agent-plan reads its config where the
    # build bakes it in, under xdg.configHome, which is this generation's
    # once linkGeneration has run. Darwin starts secret loading
    # asynchronously, so a missing key defers both steps to the watcher.
    home.activation.agentPlans = hm.dag.entryAfter (["linkGeneration"] ++ optional (config.sops.secrets != {}) "sops-nix") ''
      run --quiet env PATH=${syncPath}:"$PATH" ${planSyncRunner} \
        || warnEcho "agent-plan initialization or sync failed; the watcher tries again within 5 minutes."
    '';

    # Syncs plans a few seconds after one changes, outside every session,
    # and every 5 minutes besides, since a watch can miss a change. launchd
    # watches the directory's entries only, so agent-plan touches the
    # directory after each write it makes, a digest's or a brag file's
    # outside it included; a plan file edited in place by anything else is
    # sent by the next run. Sync's lock keeps runs from overlapping.
    launchd.agents.agent-plan-sync = mkIf pkgs.stdenv.hostPlatform.isDarwin {
      enable = true;
      config = {
        ProgramArguments = [(toString planSyncRunner) "--settle" "5s"];
        WatchPaths = [cfg.plans.dir];
        StartInterval = 300;
        ProcessType = "Background";
        EnvironmentVariables.PATH = syncPath;
        StandardOutPath = "/tmp/agent-plan-sync.log";
        StandardErrorPath = "/tmp/agent-plan-sync.log";
      };
    };

    launchd.agents.plan-mirrors = mkIf (pkgs.stdenv.hostPlatform.isDarwin && cfg.agentPlans.enable) {
      enable = true;
      config = {
        ProgramArguments = [(getExe' cfg.agentTools "plan-dash") "refresh"];
        WatchPaths = [cfg.plans.dir];
        StartInterval = 300;
        ProcessType = "Background";
        EnvironmentVariables.PATH = "${config.home.homeDirectory}/.local/bin:${config.home.profileDirectory}/bin:${syncPath}";
        StandardOutPath = "/tmp/plan-mirrors.log";
        StandardErrorPath = "/tmp/plan-mirrors.log";
      };
    };

    systemd.user = mkIf pkgs.stdenv.hostPlatform.isLinux {
      paths.agent-plan-sync = {
        Unit.Description = "Sync agents' plans when one changes";
        Path.PathChanged = cfg.plans.dir;
        Install.WantedBy = ["default.target"];
      };

      timers.agent-plan-sync = {
        Unit.Description = "Sync agents' plans every 5 minutes";
        Timer = {
          OnActiveSec = "5min";
          OnUnitActiveSec = "5min";
        };
        Install.WantedBy = ["timers.target"];
      };

      services.agent-plan-sync = {
        Unit.Description = "Sync agents' plans with the notes repository";
        Service = {
          Type = "oneshot";
          Environment = ["PATH=${syncPath}"];
          ExecStart = "${planSyncRunner} --settle 5s";
        };
      };
    };

    home.packages = with pkgs;
      [
        # For the d2 and github-activity skills; the latter fetches
        # matplotlib through uv when it runs.
        d2Png
        uv
        # modern-web-guidance retrieves current guides with npx.
        nodejs
      ]
      # Every agent is told to leave signing to `git sign-pass`, which this
      # installs. These run the git and gh on PATH, so the user's signing and
      # SSH settings apply.
      ++ [cfg.agentTools]
      ++ optional cfg.prLoop.enable (import ./review-loop.nix {
        inherit lib pkgs;
        loopTools = cfg.agentTools.approvedTools.loop;
      });
  };
}
