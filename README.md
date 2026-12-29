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
Group names use ASCII letters, digits, `_` and `-`. Case matters. If two `ask`
levels name the same group, the gate names the first level in lexical order.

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

POSTs to a closed group must have a body of at most 1 MiB and omit
`Content-Encoding`. Otherwise the gate returns HTTP 400.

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

`mcp_gate_requests_total{group,outcome}` counts each gate decision once as
`forwarded`, `refused`, `denied` or `unknown`. The gate logs and counts `forwarded`
before contacting the hub. `mcp_gate_hub_errors_total{group}` counts failures before
the hub starts to answer and excludes caller disconnects. Both counters use an
empty group for admin-only access.

## NixOS

```nix
{
  imports = [ inputs.mcp-gate.nixosModules.default ];

  services.mcp-gate = {
    enable = true;
    hubUrl = "http://127.0.0.1:63481"; # Point this at the filtering front proxy.
    authKeyFile = "/run/agenix/mcp-gate-tskey";
  };
}
```

The key is used once. The state directory holds the device afterwards. The key file
must stay readable on every start.

`localAddr` takes a loopback IP address and port. It serves `/metrics` and `/healthz`.
Local `/healthz` only tells you the process runs. Probe the tailnet address to check
the tailnet listener.

MCPHub itself must listen on loopback only. Whoever reaches it directly has every
group. On MCP paths, the hub or its front proxy must serve only declared groups,
exclude single servers and smart routes, and refuse any request with an `Origin` header.

## License

EUPL-1.2
