{
  config,
  lib,
  homeDirectory,
  ...
}:
with lib; let
  cfg = config.wgn.home.bash;
in {
  options.wgn.home.bash = {
    enable = mkEnableOption "Enables my Bash setup for home-manager";
  };

  config = mkIf cfg.enable {
    programs.bash = {
      enable = true;

      # Native installers (Claude Code's, Codex's) put programs here.
      # bashrcExtra comes before ~/.bashrc returns early in a shell that is
      # not interactive, such as `ssh devbox CMD`, which reads no other
      # file; initExtra comes after it. A login shell reads ~/.bashrc
      # through ~/.bash_profile.
      bashrcExtra = ''
        case ":$PATH:" in
          *":${homeDirectory}/.local/bin:"*) ;;
          *) export PATH="${homeDirectory}/.local/bin:$PATH" ;;
        esac
      '';
    };
  };
}
