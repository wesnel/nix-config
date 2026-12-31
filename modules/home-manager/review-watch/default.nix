{
  config,
  lib,
  pkgs,
  ...
}:
with lib;
let
  cfg = config.wgn.home.review-watch;
  reviewWatch = getExe' config.wgn.home.llm.agentTools "review-watch";
in {
  options.wgn.home.review-watch = {
    enable = mkEnableOption ''
      review-watch, which reviews each pull request that requests you or one
      of your teams and leaves the comments it proposes in your pending
      GitHub review. A timer polls every 5 minutes, without a model, and
      starts at most one review at a time, in a Claude Code session in this
      host's Emacs; a repository with no clone here is skipped. A finished
      review's session stays open until the next review starts. Each review
      spends tokens: `review-watch off` stops new ones until
      `review-watch on`, across restarts too. A review that fell short fails
      the review-watch service and shows a line in each new fish shell until
      it is retried or dismissed; `review-watch status` says what is wrong'';

    repositories = mkOption {
      type = types.nonEmptyListOf (types.strMatching "[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*");
      example = ["ngrok-private/ngrok-agent"];
      description = ''
        The GitHub repositories, as owner/name, whose pull requests it
        reviews. A request from any other is ignored.
      '';
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion = pkgs.stdenv.hostPlatform.isLinux && config.wgn.home.llm.agentSpawn.enable;
        message = "wgn.home.review-watch needs Linux, for its systemd timer and /proc, and wgn.home.llm.agentSpawn, which starts its sessions.";
      }
    ];

    programs.fish.interactiveShellInit = ''
      ${reviewWatch} status --short
    '';

    systemd.user = {
      services.review-watch = {
        Unit = {
          Description = "Look for pull requests to review, and start at most one review";
          # Emacs takes connections early in its init and then drops them,
          # which would fail the review a poll starts at boot.
          After = ["emacs.service"];
        };
        Service = {
          Type = "oneshot";
          # git and gh, and what git runs. The review itself runs in Emacs,
          # outside this unit and its time limit.
          Environment = ["PATH=${config.home.profileDirectory}/bin:/usr/bin:/bin"];
          ExecStart = "${reviewWatch} poll";
          # systemd gives a oneshot no limit, and one hung fetch would stop
          # every later poll. It stays above review-watch's own pollTimeout,
          # at which a poll that hangs says why.
          TimeoutStartSec = "15min";
        };
      };

      timers.review-watch = {
        Unit.Description = "Look for pull requests to review every 5 minutes";
        Timer.OnCalendar = "*:0/5";
        Install.WantedBy = ["timers.target"];
      };
    };
  };
}
