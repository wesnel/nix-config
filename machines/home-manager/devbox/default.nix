{emacs-config}: let
  computerName = "devbox";
  username = "wesley";
  homeDirectory = "/home/${username}";
  system = "x86_64-linux";

  deploy = {
    # Resolved through the `Host devbox` block that the ngrok machine writes
    # into ~/.ssh/config, which finds the devbox by its name in
    # secrets/wgn.yaml and wakes it if it is hibernated.
    hostname = "devbox";

    # This machine is deployed from an aarch64-darwin one, which cannot build
    # the x86_64-linux closure it is pushing.
    remoteBuild = true;
  };

  extraHomeManagerModules = [
    emacs-config.homeManagerModules.default

    (_: {
      wgn.home = {
        bash.enable = true;

        claude = {
          enable = true;
          quotaStop = 99;
        };

        codex = {
          enable = true;
          quotaStop = 99;
        };

        emacs.enable = true;
        fish.enable = true;
        git.enable = true;
        gnupg.enable = true;
        go.enable = true;
        helix.enable = true;
        man.enable = true;
        mcp-proxy.enable = true;
        otel-collector.enable = true;

        review-watch = {
          enable = true;
          organizations = ["ngrok-private"];
        };

        zellij = {
          enable = true;
          remote.enable = true;
        };
      };

      home.programs.wgn.emacs = {
        claude.enable = true;
        codex.enable = true;
      };

      # Writes ~/.ssh/config, which holds the Include of the notes ssh
      # config, so a git push in the plans clone reaches github-notes.
      programs.ssh = {
        enable = true;
        enableDefaultConfig = false;
      };
    })

    ({
      config,
      lib,
      pkgs,
      ...
    }: {
      # The GnuPG and SSH agent sockets under /run/user/1000/gnupg are
      # RemoteForward'd here by the ngrok machine's interactive ssh, which
      # holds the YubiKey. Anything that starts a local gpg-agent binds
      # those paths first and breaks the forward, so the local agent stays
      # off, the distro's socket units are masked on every activation, and
      # gpg never starts an agent itself: with no live forward it fails
      # instead, including importGpgKeys and sops-nix during a deploy.
      programs.bash.initExtra = ''
        export SSH_AUTH_SOCK=/run/user/1000/gnupg/S.gpg-agent.ssh
      '';

      home = {
        stateVersion = "25.11";

        packages = [
          # Holds ngrok's idle shutdown off while nobody is connected.
          pkgs.devbox-awake
          # Repositories pin their tools in mise.toml and run their checks
          # through `mise exec`.
          pkgs.mise
          # cgo, which `go test -race` needs, calls gcc; Ubuntu installs
          # none, and a sandboxed session cannot fetch one.
          pkgs.gcc
        ];

        # Ubuntu ships its own ~/.bashrc and ~/.profile, which home-manager
        # replaces; without this, activation refuses to overwrite them.
        backupFileExtension = "backup";

        # The activation PATH carries only the store paths home-manager puts
        # there, so systemctl has to be named in full or the loop silently
        # does nothing.
        activation.maskGpgAgentSockets = lib.hm.dag.entryAfter ["writeBoundary"] ''
          for unit in gpg-agent.socket gpg-agent-ssh.socket gpg-agent-extra.socket gpg-agent-browser.socket; do
            $DRY_RUN_CMD ${config.systemd.user.systemctlPath} --user mask --now "$unit"
          done
        '';
      };

      # The Emacs server agent-spawn starts sessions in, review-watch's among
      # them. A switch does not restart it, which would end those sessions.
      services.emacs = {
        enable = true;
        package = pkgs.wgn-emacs-nox;
      };

      # Whoever reaches this server's socket runs Lisp as the operator, and
      # Claude Code's sandbox on Linux allows every socket a command can
      # see. It hides /run/user, so the directory Emacs puts the socket in
      # leads there. Without the link the service does not start.
      systemd.user.services.emacs.Service = {
        RuntimeDirectory = "emacs-server";
        RuntimeDirectoryMode = "0700";
        # An Emacs started while the service is stopped uses it too.
        RuntimeDirectoryPreserve = "yes";
        ExecStartPre = [
          "${pkgs.coreutils}/bin/mkdir -p %h/.emacs.d/var"
          "${pkgs.coreutils}/bin/ln -sfnT %t/emacs-server %h/.emacs.d/var/server"
        ];
      };

      wgn.home.llm.agentSpawn = {
        enable = true;
        emacsclient = "${config.services.emacs.package}/bin/emacsclient";
      };

      services.gpg-agent.enable = lib.mkForce false;
      programs.gpg.settings.no-autostart = true;

      # The forwards bind into this directory, which sshd does not create
      # and the masked socket units no longer do; without it each forward
      # fails, and with ExitOnForwardFailure so does the connection.
      systemd.user.tmpfiles.rules = ["d %t/gnupg 0700 - - -"];
    })

    ({
      config,
      lib,
      pkgs,
      ...
    }: {
      # This machine belongs to an employer, so it holds no key of its own in
      # .sops.yaml: secrets are decrypted with the PGP key on the YubiKey,
      # reached through the forwarded agent. The default GnuPG home resolves
      # to the forwarded socket directory, and each decryption needs a touch
      # on ngrok. Secrets live in /run/user, so after a reboot they are back
      # only once an ssh from ngrok forwards the agent.
      sops = {
        age = {
          keyFile = lib.mkForce null;
          generateKey = lib.mkForce false;
        };

        gnupg = {
          home = "${homeDirectory}/.gnupg";
        };
      };

      # gpg finds the card's key only through the public key, which
      # importGpgKeys puts in the keyring. On a new devbox the keyring starts
      # empty, so decrypting before the import fails. A definition without
      # all of data, after and before is read as the entry's data, so this
      # gives all three, with data at the lowest priority so sops-nix's own
      # script stays the entry's data.
      home.activation.sops-nix = {
        data = lib.mkOptionDefault "";
        after = ["importGpgKeys"];
        before = [];
      };

      systemd.user = {
        # Setting sops.gnupg.home makes sops-nix wait for
        # graphical-session-pre.target, which never activates on this headless
        # machine, so secrets would only exist until the next reboot.
        services.sops-nix = {
          Install.WantedBy = lib.mkForce ["default.target"];
          # Stays active after decrypting, or the path unit below would start
          # it again while the socket exists, asking for a touch each time.
          Service.RemainAfterExit = true;
          # The path unit also starts it again after a failure. A missed
          # touch takes long enough that systemd's default start limit never
          # trips, so without this it would ask for touches indefinitely.
          Unit = {
            StartLimitIntervalSec = 600;
            StartLimitBurst = 3;
          };
        };

        # Decrypts again when ngrok's forward appears, for a boot that came
        # before it. The socket file stays after the ssh that forwarded it
        # ends, so PathExists can hold true with nothing listening; the
        # service's RemainAfterExit keeps that from starting it again, and
        # the next ssh replaces the socket. After three failures in ten
        # minutes it stops; then
        # `systemctl --user reset-failed sops-nix` and
        # `systemctl --user restart sops-nix sops-nix.path`.
        paths.sops-nix = {
          Unit.Description = "Decrypt secrets once the YubiKey is forwarded";
          Path.PathExists = "/run/user/1000/gnupg/S.gpg-agent";
          Install.WantedBy = ["default.target"];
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
    deploy
    extraHomeManagerModules
    ;
}
