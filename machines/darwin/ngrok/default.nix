{emacs-config}: let
  computerName = "ngrok";
  username = "wgn";
  homeDirectory = "/Users/${username}";
  system = "aarch64-darwin";

  extraHomeManagerModules = [
    emacs-config.homeManagerModules.default

    ({osConfig, ...}: {
      wgn.home = {
        aerospace.enable = true;

        claude = {
          enable = true;
          quotaStop = 99;
        };

        codex = {
          enable = true;
          gitStage = true;
          quotaStop = 99;
        };

        colima.enable = true;
        emacs.enable = true;
        fish.enable = true;
        fonts.enable = true;
        ghostty.enable = true;
        git.enable = true;
        gnupg.enable = true;
        go.enable = true;

        # The ngrok v4 daemon's socket, under the per-user temporary
        # directory (getconf DARWIN_USER_TEMP_DIR), so agents working on
        # ngrok-agent can drive it. Every session's commands on this Mac reach
        # it, in any repository. The daemon asks no credential of a
        # caller and acts under the operator's ngrok account: a command that
        # reaches it can create and delete endpoints that put local services
        # on the network, dial the account's private endpoints, read and
        # replace the daemon's config (whose connect URL can send the agent
        # and its credential to another server), sign the daemon out and
        # stop it. The installed ngrok4 4.0.0 looks for the socket under
        # TMPDIR, which the sandbox changes, so it needs --socket with this
        # path.
        llm.sandbox.allowedSockets = ["/private/var/folders/n0/jv6nh0qs1hv95x8x39rjpxz80000gn/T/ngrok/agent.sock"];

        llm.agentPlans = {
          enable = true;
          spacePage = "page_87dbeee203388191b06aa5c7df16daa2";
        };

        # Agents here start sessions in a buffer of the Emacs daemon
        # modules/darwin/emacs runs, through its own emacsclient.
        llm.agentSpawn = {
          enable = true;
          emacsclient = "${osConfig.services.emacs.package}/bin/emacsclient";
        };

        man.enable = true;

        mcp-proxy = {
          enable = true;
          notion = true;
          hex = true;
          datadog.enable = true;
          parallels = true;
          lima = true;
          limaDev.enable = true;
          limaDebug.enable = true;
        };

        otel-collector.enable = true;
        python.enable = true;
        yubikey.enable = true;
      };

      home.programs.wgn.emacs = {
        claude.enable = true;
        codex.enable = true;
      };
    })

    ({
      config,
      pkgs,
      ...
    }: let
      # The devbox's shared connection, which its ProxyCommand checks for too,
      # so it takes only tokens ssh expands in both options.
      controlPath = "${homeDirectory}/.ssh/control/%r@%h:%p";

      # The devbox's ssh ProxyCommand: devbox-ssh-proxy NAME REGION OWNER PORT
      # CONTROL, CONTROL being the path of ssh's control socket.
      # ngrok's proxy (scripts/devbox/ssh-proxy.sh in ngrok, downloaded to
      # ~/.local/bin) takes the EC2 instance ID, which changes each time the
      # devbox is recreated, so this finds it by the devbox's Name and Owner
      # tags, as nd devbox list does, and runs the proxy with it. ngrok's
      # proxy reads NGROK_DEVBOX_PROXY_AWS as the aws to run, and so does
      # this; its login lock below is the proxy's too, so the two share one
      # SSO login. Its stdout is the ssh stream: every command before the
      # exec writes to stderr.
      devboxSshProxy = pkgs.writeShellApplication {
        name = "devbox-ssh-proxy";
        # ps is nixpkgs' because a Nix build, which the check runs in, cannot
        # run the setuid /bin/ps.
        runtimeInputs = [pkgs.awscli2 pkgs.ssm-session-manager-plugin pkgs.buildkite-cli pkgs.coreutils pkgs.unixtools.ps];
        text = ''
          if [[ $# -ne 5 ]]; then
            echo "usage: devbox-ssh-proxy NAME REGION OWNER PORT CONTROL" >&2
            exit 2
          fi
          name=$1
          region=$2
          owner=$3
          port=$4
          control=$5

          proxy=$HOME/.local/bin/ngrok-devbox-ssh-proxy
          if [[ ! -x $proxy ]]; then
            echo "$proxy, ngrok's devbox ssh proxy, is missing. Download it with:" >&2
            echo "  mkdir -p ~/.local/bin && gh api -H 'Accept: application/vnd.github.raw+json' repos/ngrok-private/ngrok/contents/scripts/devbox/ssh-proxy.sh > $proxy && chmod 700 $proxy" >&2
            exit 1
          fi

          # The agent forwards ride on the one connection ssh shares. A
          # connection that does not share it binds the forwards over the
          # shared one's and leaves them dead when it ends. Only such a
          # connection runs this ProxyCommand, so a second one while the
          # first is open or waking the devbox is refused. The lock holds this
          # process's ID, which exec keeps for ngrok's proxy, so it is held for
          # the whole connection. The locks sit beside ssh's control sockets
          # rather than in TMPDIR, which each nix develop or direnv shell sets
          # to a directory of its own, hiding one shell's lock from another.
          locks=$HOME/.ssh/control
          mkdir -p "$locks"
          conn_lock=$locks/devbox-ssh-$name.lock

          # Prints when process $1 started, or nothing if there is no such
          # process, which ps reports by its exit status alone. It fails if ps
          # does.
          started() {
            local answer
            answer=$(LC_ALL=C TZ=UTC ps -o lstart= -p "$1" 2>&1) || [[ $? -eq 1 && -z $answer ]] || return 1
            echo "$answer"
          }

          # Ends process $1, which started at $2, and succeeds once it is gone.
          end_process() {
            local now
            for _ in {1..48}; do
              now=$(started "$1") || return 1
              [[ -n $now && $now == "$2" ]] || return 0
              kill "$1" 2>/dev/null || true
              sleep 0.1
            done
            return 1
          }

          # Succeeds if process $1, which the lock names, no longer holds a
          # connection: it has exited, its ID now belongs to a process that
          # started at another time, or it is a tunnel whose ssh is gone,
          # which this ends along with the session-manager-plugin it started.
          # A persisted master's tunnel may have lost its parent too, so only
          # a control socket that is missing or that nothing listens on shows
          # that the ssh is gone; ssh exits 255 for one it may not open as
          # well. That socket is the one the lock names, since an ssh as
          # another user has a path of its own. The plugin ends first, so that
          # while it runs the lock still names a live process.
          release_holder() {
            local now was held answer children child
            now=$(started "$1") || return 1
            [[ -n $now ]] || return 0
            # A time that does not end in its year was not written in full.
            was=$(cat "$conn_lock/started" 2>/dev/null) && [[ $was =~ [0-9]{4}\ *$ ]] || return 1
            [[ $now == "$was" ]] || return 0
            [[ $(ps -o ppid= -p "$1") -eq 1 ]] || return 1
            held=$(cat "$conn_lock/control") || return 1
            answer=$(LC_ALL=C timeout 10 /usr/bin/ssh -F /dev/null -S "$held" -O check "$name" </dev/null 2>&1) || true
            [[ $answer == *"): No such file or directory"* || $answer == *"): Connection refused"* ]] || return 1
            # pgrep exits 1 when there are none.
            children=$(/usr/bin/pgrep -P "$1") || [[ $? -eq 1 ]] || return 1
            echo "Ending process $1, a tunnel to the devbox $name whose ssh is gone." >&2
            for child in $children; do
              now=$(started "$child") || return 1
              # Its ID may have gone to another process since pgrep ran.
              [[ $(ps -o ppid= -p "$child") -eq $1 ]] || continue
              end_process "$child" "$now" || return 1
            done
            end_process "$1" "$was"
          }

          start=$(started $$)
          while ! mkdir "$conn_lock" 2>/dev/null; do
            pid=$(cat "$conn_lock/pid" 2>/dev/null || true)
            if [[ -n $pid ]] && release_holder "$pid"; then
              rm -rf "$conn_lock"
              continue
            fi
            echo "Another ssh connection to the devbox $name is open or still waking it (process ''${pid:-starting}). Run ssh again once that one is up, and it will share it; if no ssh to it is running, remove $conn_lock." >&2
            exit 1
          done
          # The ID comes last: a lock without one is refused as starting.
          echo "$control" >"$conn_lock/control"
          echo "$start" >"$conn_lock/started"
          echo $$ >"$conn_lock/pid"

          export AWS_CONFIG_FILE=${config.sops.templates."aws-config".path}
          # The ngrok devenv exports a profile for another account.
          export AWS_PROFILE=ngrok-devbox-user
          export AWS_REGION=$region
          aws=''${NGROK_DEVBOX_PROXY_AWS:-aws}
          login_lock=$locks/devbox-sso-login.lock

          session_valid() {
            "$aws" sts get-caller-identity </dev/null >/dev/null 2>&1
          }

          # The lookup needs a session before the proxy, which would log in
          # itself, runs. Concurrent connections share one device code
          # through the lock; one whose holder has exited is taken over.
          while ! session_valid; do
            if mkdir "$login_lock" 2>/dev/null; then
              trap 'rm -rf "$login_lock"' EXIT
              echo $$ >"$login_lock/pid"
              # Another connection's login may have landed since the check.
              if ! session_valid; then
                echo "The AWS SSO session has expired. Logging in with 'aws sso login --profile ngrok-noop-session-creator --use-device-code'..." >&2
                if ! "$aws" sso login --profile ngrok-noop-session-creator --use-device-code </dev/null >&2; then
                  echo "Could not log in to AWS SSO. Run 'AWS_CONFIG_FILE=$AWS_CONFIG_FILE aws sso login --profile ngrok-noop-session-creator --use-device-code', then retry ssh." >&2
                  exit 1
                fi
              fi
              rm -rf "$login_lock"
              trap - EXIT
              break
            fi
            echo "Another ssh connection is logging in to AWS SSO. Waiting..." >&2
            stale=false
            while [[ -d $login_lock ]]; do
              pid=$(cat "$login_lock/pid" 2>/dev/null || true)
              if [[ -n $pid ]] && ! kill -0 "$pid" 2>/dev/null; then
                rm -rf "$login_lock"
                stale=true
                break
              fi
              sleep 2
            done
            if [[ $stale == false ]] && ! session_valid; then
              echo "The other AWS SSO login failed. Retry ssh to log in again." >&2
              exit 1
            fi
          done

          # A hibernated devbox is stopped; terminated and shutting-down
          # instances are gone or going.
          if ! ids=$("$aws" ec2 describe-instances \
            --filters "Name=tag:Name,Values=$name" "Name=tag:Owner,Values=$owner" \
            "Name=instance-state-name,Values=pending,running,stopping,stopped" \
            --query 'Reservations[].Instances[].InstanceId' --output text </dev/null); then
            echo "Could not look up the devbox $name in $region." >&2
            exit 1
          fi
          # Text output puts the IDs on one line, or one line per page; read
          # reaches the end of input with -d "", and so returns 1.
          read -r -d "" -a found <<<"$ids" || true
          if [[ ''${#found[@]} -ne 1 ]]; then
            echo "Found ''${#found[@]} devboxes named $name owned by $owner in $region, where ssh needs one; 'nd devbox list' shows yours." >&2
            exit 1
          fi

          exec "$proxy" "$name" "''${found[0]}" "$port"
        '';
      };
    in {
      sops = {
        secrets = {
          devbox-user = {};
          devbox-name = {};
          devbox-region = {};
          aws-sso-start-url = {};
          aws-noop-account-id = {};
          aws-devbox-account-id = {};
        };

        templates = {
          # The SSO profiles of ngrok's scripts/devbox/README.md, which the
          # devbox ssh proxy and its login use through AWS_CONFIG_FILE. The
          # account IDs and start URL are ngrok's, so they stay in sops, and
          # ~/.aws/config, which the ngrok devenv writes, is left alone.
          "aws-config" = {
            content = ''
              [sso-session ngrok]
              sso_region = us-east-2
              sso_start_url = ${config.sops.placeholder.aws-sso-start-url}

              [profile ngrok-noop-session-creator]
              region = us-west-2
              sso_session = ngrok
              sso_account_id = ${config.sops.placeholder.aws-noop-account-id}
              sso_role_name = NoopSessionCreator

              [profile ngrok-devbox-user]
              region = us-west-2
              sso_session = ngrok
              sso_account_id = ${config.sops.placeholder.aws-devbox-account-id}
              sso_role_name = DevboxUser
            '';
          };

          "ssh.inc" = {
            # NOTE: The RemoteForward paths below hardcode UID 1000, which has
            # to be the user's UID on the remote. The remote also needs
            # StreamLocalBindUnlink enabled, or sshd refuses to replace socket
            # files that are already bound and every forward fails; see
            # "replacing the devbox" in the README.
            content = ''
              # The devbox is found by its Name tag through SSM, so a
              # recreated one needs no edit here. ssh keeps the first value
              # it finds for each option, so this block comes before the
              # shared one, and another devbox is one more block like it.
              Host devbox
                  ProxyCommand ${devboxSshProxy}/bin/devbox-ssh-proxy ${config.sops.placeholder.devbox-name} ${config.sops.placeholder.devbox-region} ${config.sops.placeholder.email-work} %p ${controlPath}

              # The agent forwards ride the interactive connection, so a
              # touch only follows a command run in the foreground. A
              # forward that cannot bind fails the connection rather than
              # leaving it without one. ControlPersist is bounded so an idle
              # master does not hold the devbox awake; ConnectTimeout covers
              # waking a hibernated devbox; ServerAlive ends a master whose
              # peer went away while this Mac slept.
              Host devbox devbox-*
                  User ${config.sops.placeholder.devbox-user}
                  AddKeysToAgent yes
                  ControlMaster auto
                  ControlPath ${controlPath}
                  ControlPersist 10m
                  ConnectTimeout 900
                  ServerAliveInterval 30
                  ServerAliveCountMax 3
                  ExitOnForwardFailure yes
                  RemoteForward /run/user/1000/gnupg/S.gpg-agent ${homeDirectory}/.gnupg/S.gpg-agent.extra
                  RemoteForward /run/user/1000/gnupg/S.gpg-agent.ssh ${homeDirectory}/.gnupg/S.gpg-agent.ssh
            '';
          };
        };
      };

      programs.ssh = {
        enable = true;
        enableDefaultConfig = false;

        includes = [
          "${config.sops.templates."ssh.inc".path}"
        ];
      };

      home.file.".ssh/control/.keep".text = "";

      # buildkite-cli is here for the one-time bk auth login; the devbox ssh
      # proxy calls bk to wake a hibernated devbox. bk keeps its token in the
      # login Keychain, which the agents' sandbox already denies.
      # devbox-ssh-proxy is here for flake.nix's devbox-ssh-proxy check.
      home.packages = [pkgs.buildkite-cli devboxSshProxy];

      # A command given to ssh runs in a remote bash that is neither
      # interactive nor a login shell, so neither Home Manager's bashrc nor
      # the Nix profile's PATH setup runs there: zellij is named by its path
      # in the devbox's Home Manager profile.
      programs.fish.shellAbbrs.devz = "ssh -t devbox /home/wesley/.nix-profile/bin/zellij attach -c main";
    })

    ({
      config,
      lib,
      ...
    }: {
      sops = {
        secrets = {
          email-work = {};
        };

        templates = {
          "secrets.fish" = {
            content = ''
              set -l __authinfo_elisp '
              (progn
                (require (quote auth-source))
                (require (quote cl-lib))
                (require (quote rx))
                (let* ((specs
                        (quote
                         (("NGROK_AUTHTOKEN_PROD" :host "ngrok.com" :user "${config.sops.placeholder.email-work}")
                          ("NGROK_AUTHTOKEN" :host "ngrok.com.lan" :user "all@example.com"))))
                       (fish-quote
                        (lambda (s)
                          (concat
                           (string #x27)
                           (replace-regexp-in-string
                            (string #x27) (string #x27 #x5c #x27 #x27)
                            (format "%s" s)
                            t t)
                           (string #x27)))))
                  (intern
                   (mapconcat
                    (lambda (spec)
                      (let* ((env (car spec))
                             (query (cdr spec))
                             (auth
                              (car
                               (apply
                                (function auth-source-search)
                                (append query (list :max 1 :require (list :secret))))))
                             (secret (and auth (auth-info-password auth))))
                        (unless (string-match-p
                                 (rx string-start (or alpha "_") (* (or alnum "_")) string-end)
                                 env)
                          (error "Invalid env var name: %s" env))
                        (unless secret
                          (error "No auth-source secret for %s" env))
                        (format "set -gx %s %s" env (funcall fish-quote secret))))
                    specs
                    "; "))))
              '

              set -l __authinfo_fish (
                  emacsclient \
                      --socket-name="$HOME/.emacs.d/var/server/socket/server" \
                      --alternate-editor=false \
                      --eval "$__authinfo_elisp" \
                      2>/dev/null
              )
              set -l __authinfo_status $status

              if test $__authinfo_status -eq 0; and test -n "$__authinfo_fish"; and test "$__authinfo_fish" != nil
                  set -l __authinfo_script (string unescape --style=script -- "$__authinfo_fish")
                  eval "$__authinfo_script"
              end

              set -e __authinfo_elisp __authinfo_fish __authinfo_status __authinfo_script
            '';
          };
        };
      };

      programs.fish.interactiveShellInit = lib.mkAfter ''
        source ${config.sops.templates."secrets.fish".path}
      '';
    })
  ];

  extraDarwinModules = [
    emacs-config.nixosModules.default

    (_: {
      wgn.darwin = {
        defaults.enable = true;
        emacs.enable = true;
        fish.enable = true;
        fonts.enable = true;
        homebrew.enable = true;
        networking.enable = true;
        nix.enable = true;
        paths.enable = false;
        users.enable = true;
        yubikey.enable = true;
        zen.enable = true;
      };
    })

    (_: {
      services = {
        openssh = {
          enable = true;
        };
      };
    })

    (_: {
      # Emacs reads every auth-source secret through this CLI once it is on
      # PATH, so the ngrok tokens in secrets.fish and the Gnus IMAP logins
      # have to be Login items in 1Password. The CLI reaches the desktop app
      # only with Settings > Developer > "Integrate with 1Password CLI" on.
      programs._1password.enable = true;
    })

    (_: {
      homebrew.casks = [
        "ghostty"
      ];
    })
  ];
in {
  inherit
    computerName
    username
    homeDirectory
    system
    extraHomeManagerModules
    extraDarwinModules
    ;
}
