# callPackage-style, so `.override { buildGoModule = …; }` swaps the Go.
{ lib, buildGoModule }:
buildGoModule {
  pname = "mcp-gate";
  version = "0-unstable-2026-12-29";
  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      ./go.mod
      ./go.sum
      (lib.fileset.fileFilter (f: f.hasExt "go") ./.)
    ];
  };
  vendorHash = "sha256-IRwuN0PLtnVDgXnGg07jh7dj3gDDIU1AggpHWpHt1ao=";
  subPackages = [ "cmd/mcp-gate" ];
  env.CGO_ENABLED = "0";
  # The tests are a check of their own.
  doCheck = false;
  meta = {
    description = "Limits MCPHub access per group with tailnet grants";
    homepage = "https://github.com/kradalby/mcp-gate";
    license = lib.licenses.eupl12;
    mainProgram = "mcp-gate";
  };
}
