{
  config,
  lib,
  pkgs,
  ...
}:
with lib;
let
  cfg = config.wgn.home.zellij;

  port = 8082;

  # sops-nix fails every secret when one it is told of is missing from the
  # file, so the tunnel is declared only once the file holds its keys. The
  # file's top-level keys are not encrypted.
  tunnelKeys = ["zellij-ngrok-authtoken" "zellij-ngrok-url" "email-work"];
  secretsFile = "\n" + builtins.readFile config.sops.defaultSopsFile;
  missingKeys = filter (key: !hasInfix "\n${key}:" secretsFile) tunnelKeys;

  inherit (config.sops) placeholder;

  # JSON, which ngrok reads as YAML.
  tunnelConfig = builtins.toJSON {
    version = 3;

    agent = {
      authtoken = placeholder.zellij-ngrok-authtoken;
      # The inspector on localhost:4040 would show any local process the
      # login token and cookies of each request.
      web_addr = false;
      update_check = false;
    };

    endpoints = [
      {
        name = "zellij";
        url = placeholder.zellij-ngrok-url;
        upstream.url = "http://127.0.0.1:${toString port}";

        traffic_policy.on_http_request = [
          {
            actions = [
              {
                type = "oauth";
                config.provider = "google";
              }
            ];
          }
          {
            expressions = ["!(actions.ngrok.oauth.identity.email in ['${placeholder.email-work}'])"];
            actions = [
              {
                type = "deny";
                config.status_code = 403;
              }
            ];
          }
        ];
      }
    ];
  };
in {
  options.wgn.home.zellij.remote.enable = mkEnableOption ''
    opening this machine's zellij sessions from a browser elsewhere, such as
    a phone's: zellij's web server on loopback, and an ngrok agent that
    serves it over HTTPS to the Google account in the `email-work` secret
    alone. zellij then asks for a login token of its own. Whoever passes both
    has a shell here. New sessions are shared with the web server; one
    started before this was on is not.

    The tunnel needs the secrets `email-work`, `zellij-ngrok-authtoken` and
    `zellij-ngrok-url`, the last an https:// URL on a domain of the
    authtoken's account
  '';

  config = mkIf (cfg.enable && cfg.remote.enable) (mkMerge [
    {
      assertions = [
        {
          assertion = pkgs.stdenv.hostPlatform.isLinux;
          message = "wgn.home.zellij.remote runs as systemd user services, which only Linux has.";
        }
      ];

      warnings = optional (missingKeys != []) "wgn.home.zellij.remote runs no tunnel: ${config.sops.defaultSopsFile} lacks ${concatStringsSep " and " missingKeys}.";

      programs.zellij.extraConfig = ''
        web_server_ip "127.0.0.1"
        web_server_port ${toString port}
        web_sharing "on"
      '';

      systemd.user.services.zellij-web = {
        Unit.Description = "zellij web server on loopback";

        Service = {
          ExecStart = "${getExe config.programs.zellij.package} web --start";
          Restart = "always";
          # Sessions opened from a browser run in this service's cgroup, and
          # stopping the service must not end them.
          KillMode = "process";
        };

        Install.WantedBy = ["default.target"];
      };
    }

    (mkIf (missingKeys == []) {
      sops = {
        secrets = genAttrs tunnelKeys (_: {});
        templates."zellij-ngrok.yml".content = tunnelConfig;
      };

      # Bound to sops-nix, which on some machines decrypts long after boot:
      # each time it succeeds, the tunnel starts with what it rendered. After
      # a failure the last rendered file is still there, and Requires keeps
      # the tunnel from serving it.
      systemd.user.services.zellij-ngrok = {
        Unit = {
          Description = "ngrok tunnel to the zellij web server";
          After = ["sops-nix.service"];
          Requires = ["sops-nix.service"];
          ConditionPathExists = config.sops.templates."zellij-ngrok.yml".path;
        };

        Service = {
          ExecStart = "${getExe pkgs.ngrok} start --all --config ${config.sops.templates."zellij-ngrok.yml".path} --log stderr --log-level warn";
          Restart = "always";
          RestartSec = 10;
        };

        Install.WantedBy = ["sops-nix.service"];
      };
    })
  ]);
}
