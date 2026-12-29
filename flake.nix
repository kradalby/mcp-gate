{
  description = "mcp-gate - limit MCPHub access per group with tailnet grants";

  # Pins live in .tack/pins.toml (`recomposable = true`); flake.nix only declares
  # placeholders so plain flakes can `follows` them (manic-systems/tack#260).
  inputs = {
    empty = {
      url = "file+https://raw.githubusercontent.com/NixOS/nixpkgs/619c39f6eac5d1ed6b8f073a9414baf7034b2356/nixos/tests/empty-file";
      flake = false;
    };
    nixpkgs.follows = "empty";
    go.follows = "empty";
    flake-utils.follows = "empty";
  };

  outputs =
    { self, ... }@args:
    let
      inputs = (import ./.tack) {
        overrides = args.tackOverrides or { };
        flakeInputs = args;
      };
      inherit (inputs) nixpkgs flake-utils headscale;
      kn = inputs.kranix.lib;
      callApp = pkgs: kn.callGoApp pkgs inputs.go ./package.nix { };
      common = pkgs: {
        inherit pkgs;
        root = ./.;
        pname = "mcp-gate";
        inherit (callApp pkgs) vendorHash;
        goSource = inputs.go;
        package = callApp pkgs;
        prettier = true;
        treefmtExtra.settings.global.excludes = [ ".tack/**" ];
      };
    in
    {
      overlays.default = final: _: { mcp-gate = callApp final; };
      nixosModules.default = import ./nix/module.nix { inherit callApp; };
    }
    // flake-utils.lib.eachSystem [ "x86_64-linux" "aarch64-linux" ] (
      system:
      let
        pkgs = nixpkgs.legacyPackages.${system};
        c = common pkgs;
        tools = kn.goDevTools c;
      in
      {
        packages.default = c.package;
        formatter = kn.formatter c;

        devShells.default = pkgs.mkShell {
          packages = [
            tools.go
            tools.gopls
            tools.gotools
            tools.golangci-lint
            tools.gofumpt
            (kn.formatter c)
            pkgs.prek
          ];
          shellHook = ''
            # A go.mod ahead of the pinned Go must fail loudly, not download a
            # toolchain outside the store.
            export GOTOOLCHAIN=local
            export CGO_ENABLED=0
          '';
        };

        checks = {
          build = c.package;
          gotest = kn.goTest (
            c
            // {
              goRace = true;
              testFlags = [ "-shuffle=on" ];
            }
          );
          golangci-lint = kn.goLint c;
          formatting = kn.goFormat c;
          vm = pkgs.testers.runNixOSTest (
            import ./nix/tests/grants.nix {
              module = self.nixosModules.default;
              inherit (headscale.nixosModules) testkit;
              testkitPeer = headscale.nixosModules.testkit-peer;
            }
          );
        };
      }
    );
}
