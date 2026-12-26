# services.merge-queue: runs the queue (docs/design.md). The token file is the queue account's,
# made by whoever owns the forge's accounts (the homelab's forgejo host).
self:
{ config, lib, pkgs, ... }:
let
  cfg = config.services.merge-queue;
  json = pkgs.writeText "merge-queue.json" (builtins.toJSON {
    inherit (cfg) forge logs account listen page queues;
    token_file = "/run/credentials/merge-queue.service/token";
    trials_account = cfg.trialsAccount;
    trials_token_file = "/run/credentials/merge-queue.service/trials-token";
    state = "/var/lib/merge-queue/state";
    cache = "/var/cache/merge-queue";
    every = cfg.every;
    timeout = cfg.timeout;
  });
in
{
  options.services.merge-queue = {
    enable = lib.mkEnableOption "the merge queue";
    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
    };
    forge = lib.mkOption { type = lib.types.str; description = "The forge's URL."; };
    logs = lib.mkOption { type = lib.types.str; default = ""; description = "Where a failed check's jobs and log are asked, with the queue account's token: Forgejo 16's two calls (docs/design.md D9). Empty: the forge's URL."; };
    account = lib.mkOption { type = lib.types.str; default = "merge-queue"; };
    tokenFile = lib.mkOption { type = lib.types.str; description = "The queue account's token (write on each repository), readable by root."; };
    trialsAccount = lib.mkOption { type = lib.types.str; default = "merge-queue-trials"; description = "The account that only reads each repository; its fork holds the trials (design.md D7)."; };
    trialsTokenFile = lib.mkOption { type = lib.types.str; description = "The trials account's token, readable by root."; };
    listen = lib.mkOption { type = lib.types.str; default = "127.0.0.1:8470"; };
    page = lib.mkOption { type = lib.types.str; default = ""; };
    every = lib.mkOption { type = lib.types.str; default = "30s"; };
    timeout = lib.mkOption { type = lib.types.str; default = "90m"; };
    queues = lib.mkOption {
      type = lib.types.listOf lib.types.attrs;
      default = [ ];
      description = "Each: repo, branch, checks, checks_if_changed, approval_if_changed, approvers, approvals, at_once, tell, block_on_rejected_reviews (README.md).";
    };
  };
  config = lib.mkIf cfg.enable {
    systemd.services.merge-queue = {
      description = "merge-queue: each pull request checked as it merges, then merged by itself";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      path = [ pkgs.git ];
      serviceConfig = {
        ExecStart = "${lib.getExe cfg.package} -config ${json}";
        DynamicUser = true;
        StateDirectory = "merge-queue";
        CacheDirectory = "merge-queue";
        Restart = "always";
        RestartSec = 10;
        LoadCredential = [
          "token:${cfg.tokenFile}"
          "trials-token:${cfg.trialsTokenFile}"
        ];
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
      };
    };
  };
}
