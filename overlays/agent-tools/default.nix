{
  bash,
  buildGoModule,
  cacert,
  coreutils,
  git,
  gnupg,
  lib,
  mandoc,
  nodejs,
  openssh,
  rustc,
  # wgn.home.llm.guard.credentialPaths, a path under home as ~/…, which the
  # guard falls back on where its config is absent.
  credentialPaths ? [],
  # The host's XDG config and state directories, which the programs then
  # take from the build, never from the environment of a command an agent
  # runs (internal/hostpaths). Without them, they read the environment.
  configHome ? "",
  stateHome ? "",
}: let
  # -ldflags is split at spaces.
  hostLdflags = lib.concatLists (lib.mapAttrsToList (
      var: dir:
        lib.optionals (dir != "") (
          assert lib.assertMsg (!lib.hasInfix " " dir) "agent-tools: ${var} ${dir} holds a space, which -ldflags cannot pass";
            ["-X" "github.com/wesnel/agent-tools/internal/hostpaths.${var}=${dir}"]
        )
    ) {
      builtConfigHome = configHome;
      builtStateHome = stateHome;
    });

  agent-tools = buildGoModule {
    pname = "agent-tools";
    version = "0.1.0";

    src = lib.fileset.toSource {
      root = ./.;
      fileset = lib.fileset.unions [./go.mod ./go.sum ./cmd ./internal];
    };

    # golang.org/x/mod, which reads go.mod and go.work as the go command
    # does; quic-go, the Lima private-dial broker's HTTP/3, and protobuf's
    # wire format, in which it reads the guest's requests; and, for its
    # tests alone, the privatedial client and x/net's DNS messages. A change
    # of go.mod's requirements changes this hash.
    vendorHash = "sha256-FRyL3hGHjAoEbkIXKWzuZ8+cdkRVZCh5USSa4EhflQg=";
    # Built, and tested, on its own: passthru.trashScratch.
    excludedPackages = ["cmd/trash-scratch"];
    env.CGO_ENABLED = "0";
    ldflags =
      [
        "-s"
        "-w"
        "-X"
        "github.com/wesnel/agent-tools/internal/operatorkey.defaultGPGProgram=${lib.getExe gnupg}"
        "-X"
        "github.com/wesnel/agent-tools/internal/operatorkey.defaultSSHProgram=${lib.getExe' openssh "ssh-keygen"}"
        "-X"
        "github.com/wesnel/agent-tools/internal/operatorkey.defaultEnvProgram=${lib.getExe' coreutils "env"}"
        "-X"
        "github.com/wesnel/agent-tools/internal/signpass.upstreamGit=${lib.getExe git}"
        "-X"
        "github.com/wesnel/agent-tools/internal/signpass.upstreamCA=${cacert}/etc/ssl/certs/ca-bundle.crt"
      ]
      ++ hostLdflags;

    # Without a list, the guard counts everything under home as a credential
    # where its config is absent.
    preBuild = lib.optionalString (credentialPaths != []) ''
      cat > internal/guard/credentials_built.go <<'EOF'
      package guard

      func init() {
        builtCredentialPaths = []string{${lib.concatMapStringsSep ", " builtins.toJSON credentialPaths}}
      }
      EOF
    '';

    # git-red-check(1), which `git red-check --help` shows, is its -h usage
    # as written, its NAME the usage's first sentence.
    postInstall = ''
      "$out/bin/git-red-check" -h >usage
      mkdir -p "$out/share/man/man1"
      {
        echo '.TH GIT-RED-CHECK 1'
        echo '.SH NAME'
        echo "git-red-check \- $(awk 'BEGIN { RS = "" } NR == 2 { gsub(/\n/, " "); sub(/\. .*/, ""); print; exit }' usage)"
        echo '.SH DESCRIPTION'
        echo '.nf'
        sed -e 's/\\/\\e/g' -e 's/-/\\-/g' -e 's/^/\\\&/' usage
        echo '.fi'
      } >"$out/share/man/man1/git-red-check.1"
    '';

    # The guard's TestMain links the real ssh, which TestKeyTouch runs as
    # ssh -G. The page tests run the Agent plans page's own grammar check
    # with node; without it they skip that one. The lima-mcp tests' stand-in
    # guest runs its scripts with bash, which the Linux build sandbox does
    # not otherwise have. Red-check's inline test fixtures compile and run
    # with rustc. No test runs git or gpg: gitenv.Isolate bans git, and each
    # gpg a test names is a stub it writes.
    nativeCheckInputs = [(lib.getBin bash) nodejs openssh rustc];

    # The tests run in passthru.tested, which checks.agent-tools and CI
    # build: what machines deploy never waits on, or fails with, a test.
    doCheck = false;
    # gitenv.Isolate's banned git appends each call to the file
    # GITENV_BANNED_CALLS names, so a test that swallows its failure still
    # fails the check.
    passthru.tested = agent-tools.overrideAttrs {
      doCheck = true;
      preCheck = ''
        export GITENV_BANNED_CALLS="$TMPDIR/gitenv-banned-calls"
        : >"$GITENV_BANNED_CALLS"
      '';
      postCheck = ''
        if [ -s "$GITENV_BANNED_CALLS" ]; then
          echo "agent-tools: these tests ran git, which gitenv.Isolate bans (directory: command):" >&2
          cat "$GITENV_BANNED_CALLS" >&2
          exit 1
        fi
      '';
      # `git red-check --help` finds the page postInstall writes, as the
      # operator's git and man do, and shows its NAME.
      doInstallCheck = true;
      nativeInstallCheckInputs = [git mandoc];
      installCheckPhase = ''
        runHook preInstallCheck
        HOME="$TMPDIR" PATH="$out/bin:$PATH" MANPATH="$out/share/man" MANPAGER=cat PAGER=cat \
          git red-check --help >page 2>&1 || status=$?
        if [[ ''${status:-0} != 0 ]] || ! grep -q 'git-red-check - ' page; then
          echo "agent-tools: git red-check --help exited ''${status:-0} without git-red-check(1)'s NAME:" >&2
          cat page >&2
          exit 1
        fi
        runHook postInstallCheck
      '';
    };

    # The MCP tools the guard lets through (reads) or asks the operator
    # about (confirms), per service, for mcp-proxy's tool filters.
    passthru.mcpTools = builtins.fromJSON (builtins.readFile ./internal/guard/mcp.json);
    passthru.routinePlanTools = builtins.fromJSON (builtins.readFile ./cmd/agent-ops/plan-tools.json);
    passthru.readOnlyTools = builtins.fromJSON (builtins.readFile ./cmd/agent-ops/read-tools.json);

    # The managed Lima VM's guest UDP shim, for its linux/arm64 guest.
    passthru.guestShim = guestShim;

    passthru.trashScratch = trashScratch;

    # Each focused review's contract, by route, as `agent-review --reviewer
    # ROUTE` builds it (focus.contract in internal/review): the general
    # contract up to its Checks heading, then internal/review/ROUTE.md.
    # TestFocusContracts holds the Go side to the same heading. The routes
    # are routes.Known's, from the same known.json, and the Claude Code
    # module gives each its ROUTE-reviewer agent.
    passthru.focusPrompts = let
      parts = lib.splitString "\n## Checks\n" (builtins.readFile ./internal/review/reviewer.md);
    in
      assert lib.assertMsg (builtins.length parts == 2) "agent-tools: reviewer.md needs exactly one `## Checks` heading, where the focused contracts split it";
        lib.genAttrs (builtins.fromJSON (builtins.readFile ./internal/routes/known.json))
        (route: builtins.head parts + "\n" + builtins.readFile (./internal/review + "/${route}.md"));

    meta.description = "agent-pr (pull requests), agent-ops (MCP, hooks and checkout setup), git-sign-pass (the signing pass), git-red-check (checks a commit's tests fail without its change), agent-review (reviews a range, a branch, uncommitted work or a pull request with reviewers that did not write it, and keeps their findings), git-push-guard (keeps private history out of public repositories), git-task-worktree (creates a task worktree from a sandboxed session), agent-plan (agents' plan files and event logs) and plan-dash (the Agent plans page's documents)";
  };

  # Built from the same module and vendored dependencies, which do not
  # depend on the target; only the build is cross-compiled, so the shim's
  # tests, which agent-tools.tested runs, are not run here.
  guestShim = buildGoModule {
    pname = "lima-udp-shim";
    inherit (agent-tools) version src vendorHash;
    subPackages = ["cmd/lima-udp-shim"];
    env.CGO_ENABLED = "0";
    preBuild = "export GOOS=linux GOARCH=arm64";
    ldflags = ["-s" "-w"];
    doCheck = false;
    meta.description = "The managed Lima VM's guest UDP shim, for linux/arm64";
  };

  # trash-scratch, which runs outside the sandbox, with trashCommand, git,
  # GNU realpath, which resolves the protected paths as trash-scratch.sh
  # did, and protectedPaths, the absolute paths the sandbox keeps from
  # writes, compiled in, so that no caller can change them; and with the
  # host's config directory, from which it reads the plans as agent-plan
  # does. Its tests run as it builds.
  trashScratch = {
    trashCommand,
    protectedPaths,
  }:
    assert lib.assertMsg (!lib.any (lib.hasInfix "\n") ([trashCommand] ++ protectedPaths))
    "trash-scratch: a trash command or protected path holds a newline, which built.go's lines cannot";
      buildGoModule {
        pname = "trash-scratch";
        inherit (agent-tools) version src vendorHash;
        subPackages = ["cmd/trash-scratch"];
        env.CGO_ENABLED = "0";
        ldflags = ["-s" "-w"] ++ hostLdflags;
        # Each setting is a line of its own between newlines in the
        # program, where the install check finds it whole, never as the
        # start of a longer one.
        preBuild = ''
          cat > cmd/trash-scratch/built.go <<'EOF'
          package main

          import "strings"

          const (
            builtTrash     = ${builtins.toJSON "\n${trashCommand}\n"}
            builtProtected = ${builtins.toJSON ("\n" + lib.concatMapStrings (p: p + "\n") protectedPaths)}
          )

          func init() {
            trashCommand = strings.Trim(builtTrash, "\n")
            gitProgram = ${builtins.toJSON (lib.getExe git)}
            realpathProgram = ${builtins.toJSON (lib.getExe' coreutils "realpath")}
            protectedPaths = strings.FieldsFunc(builtProtected, func(r rune) bool { return r == '\n' })
          }
          EOF
        '';
        # The tests set their own settings, so the installed program is
        # checked for those compiled in: it refuses a tracked file, which
        # only its git finds tracked, after its realpath resolves the
        # protected paths, where a build without its programs refuses every
        # call; and it holds the trash command and every protected path,
        # each a whole line.
        doInstallCheck = true;
        nativeInstallCheckInputs = [git];
        installCheckPhase = ''
          runHook preInstallCheck
          git init -q "$TMPDIR/repo"
          echo tracked >"$TMPDIR/repo/tracked"
          git -C "$TMPDIR/repo" add tracked
          status=0
          (cd "$TMPDIR/repo" && "$out/bin/trash-scratch" tracked) 2>refusal || status=$?
          if [[ $status != 2 ]] || ! grep -q 'tracked contains a tracked path' refusal; then
            echo "trash-scratch: exit $status, not a refusal of a tracked file:" >&2
            cat refusal >&2
            exit 1
          fi
          for setting in ${lib.escapeShellArgs ([trashCommand] ++ protectedPaths)}; do
            if ! grep -qaxF -- "$setting" "$out/bin/trash-scratch"; then
              echo "trash-scratch: $setting is not compiled in" >&2
              exit 1
            fi
          done
          runHook postInstallCheck
        '';
        meta.mainProgram = "trash-scratch";
        meta.description = "trash-scratch: moves a sandboxed Claude Code session's untracked worktree and scratch paths to the Trash";
      };
in
  agent-tools
