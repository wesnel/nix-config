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

        codex.enable = true;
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

        llm.agentPlans.enable = true;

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

    ({config, ...}: {
      sops = {
        secrets = {
          devbox-host = {};
          devbox-user = {};
        };

        templates = {
          "ssh.inc" = {
            # NOTE: The RemoteForward paths below hardcode UID 1000, which has
            # to be the user's UID on the remote. The remote also needs
            # StreamLocalBindUnlink enabled, or sshd refuses to replace socket
            # files that are already bound and every forward fails; see
            # "replacing the devbox" in the README.
            content = ''
              Host devbox devbox-* !devbox-agent
                  HostName ${config.sops.placeholder.devbox-host}
                  User ${config.sops.placeholder.devbox-user}
                  ForwardAgent yes
                  AddKeysToAgent yes
                  ControlMaster auto
                  ControlPath ~/.ssh/control/%r@%h:%p
                  ControlPersist yes

              # Used only by the devbox-agent-forward launchd service to
              # maintain RemoteForward sockets independently of Mosh sessions.
              # It must not share the devbox master, which is excluded above:
              # ssh keeps the first value it finds for each option. A forward
              # that cannot bind ends the connection, so the service starts
              # it again instead of holding one without its forwards.
              Host devbox-agent
                  HostName ${config.sops.placeholder.devbox-host}
                  User ${config.sops.placeholder.devbox-user}
                  ControlMaster no
                  ControlPath none
                  ExitOnForwardFailure yes
                  ServerAliveInterval 30
                  ServerAliveCountMax 3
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

    (_: {
      launchd.user.agents.devbox-agent-forward = {
        serviceConfig = {
          ProgramArguments = ["/usr/bin/ssh" "-N" "devbox-agent"];
          EnvironmentVariables = {
            SSH_AUTH_SOCK = "${homeDirectory}/.gnupg/S.gpg-agent.ssh";
          };
          KeepAlive = true;
          ThrottleInterval = 30;
          StandardErrorPath = "/tmp/devbox-agent-forward.log";
          StandardOutPath = "/tmp/devbox-agent-forward.log";
        };
      };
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
