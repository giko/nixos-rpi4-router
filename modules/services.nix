{ config, lib, options, ... }:
let
  cfg = config.router;
  scfg = cfg.ssh;
in
{
  options.router.ssh = {
    enable = lib.mkOption { type = lib.types.bool; default = true; };
    permitRootLogin = lib.mkOption { type = lib.types.bool; default = true; };
    passwordAuth = lib.mkOption { type = lib.types.bool; default = true; };
    authorizedKeys = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [];
      description = "SSH authorized public keys for root.";
    };
  };

  config = lib.mkIf cfg.enable {
    services.openssh = lib.mkIf scfg.enable {
      enable = true;
      settings = {
        PermitRootLogin = if scfg.permitRootLogin then "yes" else "no";
        PasswordAuthentication = scfg.passwordAuth;
      };
    };

    users.users.root.openssh.authorizedKeys.keys = lib.mkIf (scfg.authorizedKeys != []) scfg.authorizedKeys;

    services.chrony = {
      enable = true;
      # The Pi can boot without a valid clock. AdGuard's DNS-over-TLS then
      # fails certificate checks, so Chrony must be able to start without DNS.
      # Keep the normal time servers and respect explicit server lists and NTS.
      servers = lib.mkIf (!config.services.chrony.enableNTS) (
        lib.mkDefault (lib.unique ([
          "162.159.200.1" # time.cloudflare.com
          "162.159.200.123"
        ] ++ config.networking.timeServers))
      );
      # Avoid synchronous hostname lookups at startup. makestep also works
      # when the first usable time sample arrives after WAN DHCP completes.
      initstepslew.enabled = lib.mkDefault false;
      extraConfig = ''
        makestep 1 -1
      '';
    } // lib.optionalAttrs (options.services.chrony ? makestep) {
      # NixOS 26.11 generates a second makestep by default. Its typed limit
      # requires a positive integer, so keep the unlimited directive above.
      makestep.enable = false;
    };
  };
}
