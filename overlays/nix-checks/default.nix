{
  buildGoModule,
  lib,
}:
# The programs the flake's checks and modules' build checks run, one
# command per check under cmd/, each exiting non-zero on any failure.
buildGoModule {
  pname = "nix-checks";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [./go.mod ./cmd ./internal];
  };

  vendorHash = null;
  env.CGO_ENABLED = "0";
  ldflags = ["-s" "-w"];

  meta.description = "The checks of nix-config's flake checks and build checks";
}
