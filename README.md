# mcp-gate

mcp-gate is a small proxy in front of [MCPHub](https://github.com/samanhappy/mcphub).
The tailnet policy names the hub groups a caller may use, and the gate does what the
policy says. There is no login, no token and no state.

```
agent ──> mcp-gate ──> MCPHub
             ^ rights of this device, right now
             │
         tailnet policy
```

It joins the tailnet as a device of its own. Clients use
`https://mcp-gate.<tailnet>.ts.net/mcp/<group>`.

## Grants

The capability is `kradalby.no/cap/mcphub`, on the gate's tag:

| Field    | Meaning                                                                                                  |
| -------- | -------------------------------------------------------------------------------------------------------- |
| `groups` | hub groups this caller may use, by exact name                                                            |
| `ask`    | closed groups this caller can ask for, by level. Gives no right; the gate uses it to say what to ask for |
| `admin`  | `true` gives every group, the dashboard and the hub's own API                                            |

Grants add up: a caller has the `groups` of all grants that count at that moment.

```json
{
  "src": ["tag:agent"],
  "dst": ["tag:mcp-gate"],
  "ip": ["tcp:443"],
  "app": {
    "kradalby.no/cap/mcphub": [
      {
        "groups": ["dev", "research"],
        "ask": { "elevated": ["groceries"], "critical": ["mail-write"] }
      }
    ]
  }
}
```

A mistake never opens anything. A misspelled group matches nothing. A value that does
not parse, such as `"group"` for `"groups"`, refuses that caller everything and counts
as `unknown` in `mcp_gate_requests_total`.

The gate knows groups, not tools. To limit tools, give the hub a smaller group. In
MCPHub, a tool limit does not limit prompts and resources, so list those too.

## Temporary access

The gate needs nothing extra. A second grant counts only while the device carries a
posture attribute, which an approval app sets for a limited time:

```json
{
  "src": ["tag:agent"],
  "srcPosture": ["posture:jit-elevated"],
  "dst": ["tag:mcp-gate"],
  "ip": ["tcp:443"],
  "app": {
    "kradalby.no/cap/mcphub": [{ "groups": ["groceries"] }]
  }
}
```

A tool call to a closed group is answered with a tool error that says what to do:

```
NOT RUN: groceries is closed for this device.
Ask tsjit for "elevated" with its tool request_access, and give your reason.
Then call this tool again.
```

## Rules

The gate asks Tailscale who calls on every request, so a right that ends stops the next
call, also in a session that is already open. A call that already runs may finish.

1. `/mcp/<group>`, with the group in `groups`: forward.
2. The group is only in `ask`: connecting and listing still work, so no client needs a
   restart after an approval. A tool call gets the refusal above. Everything else gets
   an MCP error.
3. The group is in neither: 403.
4. Every other path, such as the dashboard, needs `admin`. Only `/healthz` is open.
   `/debug` and `/metrics` on the tailnet need `kradalby.no/cap/ops`.
5. Any doubt or failure is a refusal.

The gate reads a request body only in rule 2. It then forwards its own copy of what it
checked, never the caller's bytes or method headers, so the hub cannot read the request
differently. It logs device, group and outcome, never arguments.

## NixOS

```nix
{
  imports = [ inputs.mcp-gate.nixosModules.default ];

  services.mcp-gate = {
    enable = true;
    hubUrl = "http://127.0.0.1:3000";
    authKeyFile = "/run/agenix/mcp-gate-tskey";
  };
}
```

The key is used once. The state directory holds the device afterwards. `/metrics` and
`/healthz` are also on `localAddr`, loopback only.

MCPHub itself must listen on loopback only: whoever reaches it directly has every group.

## License

EUPL-1.2
