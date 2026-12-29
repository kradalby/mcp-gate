# What a policy means on a real tailnet: headscale, tsnet and real clients, with
# a stand-in for MCPHub. The rules in all their variants are in the Go tests.
{
  module,
  testkit,
  testkitPeer,
}:
{
  name = "mcp-gate-grants";

  nodes = {
    # The headscale, and a client of it, on one machine.
    agent.imports = [
      testkit
      testkitPeer
    ];
    stranger.imports = [ testkitPeer ];

    server =
      { lib, pkgs, ... }:
      {
        imports = [ module ];

        services.mcp-gate = {
          enable = true;
          hubUrl = "http://127.0.0.1:8000";
          controlUrl = "http://agent";
          authKeyFile = "/root/tskey";
        };
        # The test makes the key first.
        systemd.services.mcp-gate.wantedBy = lib.mkForce [ ];

        systemd.services.hub = {
          wantedBy = [ "multi-user.target" ];
          serviceConfig.ExecStart = "${lib.getExe pkgs.python3} ${./hub.py}";
        };

        # Without CAP_NET_ADMIN tsnet sends from the interface of the default
        # route, and the driver's own network would be that.
        networking = {
          useDHCP = false;
          interfaces.eth0.useDHCP = lib.mkForce false;
          defaultGateway = {
            address = "192.168.1.254";
            interface = "eth1";
          };
        };
      };
  };

  testScript = builtins.readFile ./grants.py;
}
