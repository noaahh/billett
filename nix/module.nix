{
  config,
  lib,
  ...
}:

let
  cfg = config.services.billett;
  inherit (lib) mkOption types;

  # Rejects store paths, so a secret given as a path literal fails instead of
  # being copied into the world-readable store.
  secretPath = types.nullOr (
    types.pathWith {
      inStore = false;
      absolute = true;
    }
  );

  # Secrets billett can read from a file through its <NAME>_FILE variable.
  # They reach the service as systemd credentials, so the files can stay
  # root-only (sops-nix, agenix) while the dynamic user still reads them.
  credentials = lib.filterAttrs (_: c: c.file != null) {
    auth-password = {
      variable = "BILLETT_AUTH_PASSWORD";
      file = cfg.authPasswordFile;
    };
    gmail-client-id = {
      variable = "BILLETT_GMAIL_CLIENT_ID";
      file = cfg.gmail.clientIdFile;
    };
    gmail-client-secret = {
      variable = "BILLETT_GMAIL_CLIENT_SECRET";
      file = cfg.gmail.clientSecretFile;
    };
    gmail-refresh-token = {
      variable = "BILLETT_GMAIL_REFRESH_TOKEN";
      file = cfg.gmail.refreshTokenFile;
    };
    gmail-web-client-id = {
      variable = "BILLETT_GMAIL_WEB_CLIENT_ID";
      file = cfg.gmail.webClientIdFile;
    };
    gmail-web-client-secret = {
      variable = "BILLETT_GMAIL_WEB_CLIENT_SECRET";
      file = cfg.gmail.webClientSecretFile;
    };
  };

  gmailFiles = [
    cfg.gmail.clientIdFile
    cfg.gmail.clientSecretFile
    cfg.gmail.refreshTokenFile
  ];

  gmailWebFiles = [
    cfg.gmail.webClientIdFile
    cfg.gmail.webClientSecretFile
  ];

  # IPv6 literals need brackets before the port.
  listenAddress =
    if lib.hasInfix ":" cfg.address then
      "[${cfg.address}]:${toString cfg.port}"
    else
      "${cfg.address}:${toString cfg.port}";
in
{
  options.services.billett = {
    enable = lib.mkEnableOption "billett, the SBB receipt journey log";

    package = mkOption {
      type = types.package;
      description = "The billett package to run.";
    };

    address = mkOption {
      type = types.str;
      default = "127.0.0.1";
      example = "0.0.0.0";
      description = ''
        Address to listen on. billett refuses a non-loopback address unless
        `BILLETT_AUTH_USERNAME` and the auth password are set.
      '';
    };

    port = mkOption {
      type = types.port;
      default = 8080;
      description = ''
        Port to listen on. The service has no capabilities, so ports below
        1024 do not work.
      '';
    };

    stateDir = mkOption {
      type = types.str;
      default = "/var/lib/billett";
      readOnly = true;
      description = ''
        Where the service keeps its state, for backups to point at. Fixed
        because it comes from systemd's StateDirectory under DynamicUser.
      '';
    };

    databasePath = mkOption {
      type = types.str;
      default = "${cfg.stateDir}/billett.sqlite";
      defaultText = lib.literalExpression ''"''${config.services.billett.stateDir}/billett.sqlite"'';
      readOnly = true;
      description = "The SQLite database the service uses.";
    };

    publicUrl = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "https://billett.example.com";
      description = ''
        Address the dashboard is reached at, passed as `BILLETT_PUBLIC_URL`.
        The Gmail consent flow's redirect URI is this plus
        `/api/gmail/callback`, which the Web application OAuth client has to
        list. Required with `gmail.webClientIdFile`.
      '';
    };

    environment = mkOption {
      type = types.attrsOf types.str;
      default = { };
      example = {
        BILLETT_AUTH_USERNAME = "noah";
        BILLETT_GMAIL_INTERVAL = "15m";
        BILLETT_RAW_ARCHIVE_DIR = "/var/lib/billett/raw";
      };
      description = ''
        Non-secret environment for the service, such as
        `BILLETT_AUTH_USERNAME`, `BILLETT_GMAIL_INTERVAL`,
        `BILLETT_GMAIL_LOOKBACK`, `BILLETT_GMAIL_QUERY`, `OSRM_URL` or
        `OVERPASS_URL`. Values land in the world-readable Nix store, so put
        secrets in `environmentFile` or the `*File` options. The service can
        only write below `stateDir`, so `BILLETT_RAW_ARCHIVE_DIR` has to point
        there.
      '';
    };

    environmentFile = mkOption {
      type = secretPath;
      default = null;
      example = "/run/secrets/billett.env";
      description = ''
        File with `KEY=value` lines for secrets that have no `*File` option,
        such as `GEOPS_API_KEY`. systemd reads it as root before dropping to
        the service user.
      '';
    };

    authPasswordFile = mkOption {
      type = secretPath;
      default = null;
      example = "/run/secrets/billett-auth-password";
      description = ''
        File holding the basic auth password, passed as
        `BILLETT_AUTH_PASSWORD_FILE`. Set `BILLETT_AUTH_USERNAME` in
        `environment` with it.
      '';
    };

    gmail = {
      clientIdFile = mkOption {
        type = secretPath;
        default = null;
        description = "File holding the Gmail OAuth client ID, passed as `BILLETT_GMAIL_CLIENT_ID_FILE`.";
      };
      clientSecretFile = mkOption {
        type = secretPath;
        default = null;
        description = "File holding the Gmail OAuth client secret, passed as `BILLETT_GMAIL_CLIENT_SECRET_FILE`.";
      };
      refreshTokenFile = mkOption {
        type = secretPath;
        default = null;
        description = ''
          File holding the Gmail refresh token from `billett gmail-auth`,
          passed as `BILLETT_GMAIL_REFRESH_TOKEN_FILE`. Gmail polling runs
          when the client ID, secret and this token are all set. A grant made
          from the dashboard takes precedence over it.
        '';
      };
      webClientIdFile = mkOption {
        type = secretPath;
        default = null;
        description = ''
          File holding the client ID of the Web application OAuth client,
          passed as `BILLETT_GMAIL_WEB_CLIENT_ID_FILE`. With it the dashboard
          offers "Reconnect Gmail", and polling runs even before a refresh
          token exists. Needs `webClientSecretFile` and `publicUrl`.
        '';
      };
      webClientSecretFile = mkOption {
        type = secretPath;
        default = null;
        description = "File holding the Web application OAuth client secret, passed as `BILLETT_GMAIL_WEB_CLIENT_SECRET_FILE`.";
      };
    };

    installCli = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Whether to put the `billett` CLI on the system path. Its commands
        default to `./data/billett.sqlite`, so point them at the service's
        database with `BILLETT_DB=/var/lib/billett/billett.sqlite` or `-db`.
        `billett backup` is safe while the service runs; commands that write
        should run with the service stopped, or files they create in the state
        directory end up owned by root.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        # billett itself refuses a partial set at startup; failing at
        # evaluation saves a deploy that would crash-loop.
        assertion = lib.all (f: f == null) gmailFiles || lib.all (f: f != null) gmailFiles;
        message = "services.billett.gmail: set clientIdFile, clientSecretFile and refreshTokenFile together, or none of them.";
      }
      {
        assertion = lib.all (f: f == null) gmailWebFiles || lib.all (f: f != null) gmailWebFiles;
        message = "services.billett.gmail: set webClientIdFile and webClientSecretFile together, or neither.";
      }
      {
        assertion = cfg.gmail.webClientIdFile == null || cfg.publicUrl != null;
        message = "services.billett.gmail.webClientIdFile needs services.billett.publicUrl for the consent redirect URI.";
      }
    ];

    environment.systemPackages = lib.mkIf cfg.installCli [ cfg.package ];

    systemd.services.billett = {
      description = "billett journey log";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];

      environment = {
        BILLETT_ADDR = listenAddress;
        BILLETT_DB = cfg.databasePath;
      }
      // lib.optionalAttrs (cfg.publicUrl != null) { BILLETT_PUBLIC_URL = cfg.publicUrl; }
      // lib.mapAttrs' (name: c: lib.nameValuePair "${c.variable}_FILE" "%d/${name}") credentials
      // cfg.environment;

      serviceConfig = {
        ExecStart = "${lib.getExe cfg.package} serve";
        Restart = "on-failure";
        RestartSec = "5s";

        DynamicUser = true;
        StateDirectory = "billett";
        StateDirectoryMode = "0700";
        WorkingDirectory = cfg.stateDir;
        UMask = "0077";

        EnvironmentFile = lib.mkIf (cfg.environmentFile != null) cfg.environmentFile;
        LoadCredential = lib.mapAttrsToList (name: c: "${name}:${c.file}") credentials;

        # Outbound HTTPS to Gmail, OSRM, Overpass and transport.opendata.ch
        # only needs inet sockets plus the read-only CA bundle and
        # resolv.conf, which ProtectSystem=strict leaves readable. AF_UNIX
        # stays for the journal.
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
        ];
        CapabilityBoundingSet = "";
        AmbientCapabilities = "";
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        PrivateUsers = true;
        DevicePolicy = "closed";
        ProtectClock = true;
        ProtectControlGroups = true;
        ProtectHostname = true;
        ProtectKernelLogs = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectProc = "invisible";
        ProcSubset = "pid";
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        RemoveIPC = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
          "~@resources"
        ];
        SystemCallErrorNumber = "EPERM";
      };
    };
  };
}
