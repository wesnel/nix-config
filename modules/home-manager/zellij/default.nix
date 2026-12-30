{
  config,
  lib,
  ...
}:
with lib;
let
  cfg = config.wgn.home.zellij;
in {
  imports = [./remote.nix];

  options.wgn.home.zellij = {
    enable = mkEnableOption "Enables my Zellij setup for home-manager";
  };

  config = mkIf cfg.enable {
    programs.zellij = {
      enable = true;

      # The shell integrations start Zellij automatically for every
      # interactive shell, which nests sessions inside an existing one.
      enableBashIntegration = false;
      enableFishIntegration = false;

      # The preset starts locked, so its other keys wait for Ctrl g and the
      # programs in a pane keep theirs. Alt a visits the next pane that needs
      # the operator, in any tab or session, such as a Claude Code session
      # whose plan has open questions (agent-plan remind marks it); Alt A
      # lists them. A terminal Emacs in a pane never sees either key.
      extraConfig = ''
        keybinds preset="unlock-first" {
            shared_among "normal" "locked" {
                bind "Alt a" { GoToNextAttention; }
                bind "Alt Shift a" { ToggleSessionCard; }
            }
        }
      '';
    };
  };
}
