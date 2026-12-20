{
  description = "merge-queue: a merge queue for Forgejo";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs =
    { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      each = f: nixpkgs.lib.genAttrs systems (s: f nixpkgs.legacyPackages.${s});
    in
    {
      packages = each (pkgs: {
        default = pkgs.buildGoModule {
          pname = "merge-queue";
          version = self.shortRev or "dirty";
          src = self;
          vendorHash = null; # the standard library only
          subPackages = [ "cmd/merge-queue" ];
          nativeCheckInputs = [ pkgs.git ];
          meta.mainProgram = "merge-queue";
        };
      });
      nixosModules.default = import ./nix/module.nix self;
    };
}
