{
  description = "billett: SBB receipt emails as a personal journey log";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      inherit (nixpkgs) lib;

      systems = [
        "x86_64-linux"
        "aarch64-linux"
        # No x86_64-darwin: nixpkgs 26.11 dropped it.
        "aarch64-darwin"
      ];
      forAllSystems = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      # The repo has no release tags yet; the commit tells deployed builds
      # apart, and a dirty tree says so instead of passing for a commit.
      version = "0.1.0+${self.shortRev or self.dirtyShortRev or "dirty"}";
    in
    {
      packages = forAllSystems (pkgs: rec {
        billett = pkgs.callPackage ./nix/package.nix { inherit version; };
        default = billett;
      });

      nixosModules.default =
        { lib, pkgs, ... }:
        {
          imports = [ ./nix/module.nix ];
          services.billett.package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        };
      nixosModules.billett = self.nixosModules.default;

      checks = forAllSystems (
        pkgs:
        {
          package = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        }
        // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          # Evaluates a minimal host with every option set and builds only the
          # unit file, which needs no KVM, then checks the secrets arrive as
          # credentials rather than in the environment.
          module =
            let
              host = lib.nixosSystem {
                modules = [
                  self.nixosModules.default
                  {
                    nixpkgs.hostPlatform = pkgs.stdenv.hostPlatform.system;
                    boot.loader.grub.enable = false;
                    fileSystems."/" = {
                      device = "none";
                      fsType = "tmpfs";
                    };
                    system.stateVersion = "26.11";
                    services.billett = {
                      enable = true;
                      address = "::";
                      installCli = true;
                      publicUrl = "https://billett.example.com";
                      environment.BILLETT_AUTH_USERNAME = "billett";
                      environmentFile = "/run/secrets/billett.env";
                      authPasswordFile = "/run/secrets/billett-auth-password";
                      gmail = {
                        clientIdFile = "/run/secrets/gmail-client-id";
                        clientSecretFile = "/run/secrets/gmail-client-secret";
                        refreshTokenFile = "/run/secrets/gmail-refresh-token";
                        webClientIdFile = "/run/secrets/gmail-web-client-id";
                        webClientSecretFile = "/run/secrets/gmail-web-client-secret";
                      };
                    };
                  }
                ];
              };
              unit = host.config.systemd.units."billett.service".unit;
            in
            pkgs.runCommand "billett-module-check" { } ''
              file=${unit}/billett.service
              grep -F 'Environment="BILLETT_ADDR=[::]:8080"' "$file"
              grep -F 'Environment="BILLETT_DB=/var/lib/billett/billett.sqlite"' "$file"
              grep -F 'Environment="BILLETT_AUTH_PASSWORD_FILE=%d/auth-password"' "$file"
              grep -F 'Environment="BILLETT_GMAIL_REFRESH_TOKEN_FILE=%d/gmail-refresh-token"' "$file"
              grep -F 'LoadCredential=gmail-client-secret:/run/secrets/gmail-client-secret' "$file"
              grep -F 'Environment="BILLETT_GMAIL_WEB_CLIENT_SECRET_FILE=%d/gmail-web-client-secret"' "$file"
              grep -F 'LoadCredential=gmail-web-client-id:/run/secrets/gmail-web-client-id' "$file"
              grep -F 'Environment="BILLETT_PUBLIC_URL=https://billett.example.com"' "$file"
              grep -F 'EnvironmentFile=/run/secrets/billett.env' "$file"
              grep -F 'DynamicUser=true' "$file"
              touch $out
            '';
        }
      );

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
