{
  buildGoModule,
  fetchFromGitHub,
  lib,
}:
buildGoModule rec {
  pname = "mcp-proxy";
  version = "1.8.0";

  src = fetchFromGitHub {
    owner = "TBXark";
    repo = "mcp-proxy";
    tag = "v${version}";
    hash = "sha256-uY4AMgiGIs1cFDK6LhyGiCApJzgbhw3gJuQe4GTWFWE=";
  };

  # -authorize also reads the address the browser was sent back to from
  # standard input, so a machine the browser's redirect to localhost cannot
  # reach, such as the devbox over SSH or Mosh, signs in without a port
  # forward. Ours alone, not offered upstream; it touches only oauth.go's
  # -authorize path, so a bump that conflicts there needs it rewritten.
  patches = [./paste-callback.patch];

  vendorHash = "sha256-zenIHKflKmBnzavE0c4y33X6HC+swOUDFo/VKJn5RXw=";
  env.CGO_ENABLED = "0";
  ldflags = ["-s" "-w" "-X main.BuildVersion=${version}"];

  meta = {
    description = "MCP proxy that aggregates servers behind one HTTP listener, with tool filters and OAuth to remote servers";
    homepage = "https://github.com/TBXark/mcp-proxy";
    license = lib.licenses.mit;
    # nixpkgs' mcp-proxy is a different project with the same binary name.
    mainProgram = "mcp-proxy";
  };
}
