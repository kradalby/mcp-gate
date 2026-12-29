import json
import shlex

CAP = "kradalby.no/cap/mcphub"
CALL = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "send"}})
LIST = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/list"})


def grant(tag, *values):
    app = {"app": {CAP: list(values)}} if values else {}
    return {"src": [f"tag:{tag}"], "dst": ["tag:gate"], "ip": ["tcp:80"], **app}


def set_policy(*grants):
    tags = {f"tag:{t}": [] for t in ("gate", "agent", "stranger")}
    policy = json.dumps({"tagOwners": tags, "grants": grants})
    agent.succeed(f"echo {shlex.quote(policy)} >/tmp/policy.json")
    agent.succeed("headscale policy set /tmp/policy.json")


def join(machine, tag):
    key = agent.succeed(f"hs-authkey tag:{tag}").strip()
    machine.succeed(
        "systemctl start tailscaled",
        f"tailscale up --timeout=60s --login-server http://agent --auth-key {key}",
    )


def post(path, body):
    return (
        "curl -s --max-time 20 -H 'Mcp-Session-Id: s1'"
        f" -d {shlex.quote(body)} {gate}{path}"
    )


def expect(machine, path, body, want):
    """Waits, since a new policy takes a moment to reach the gate."""
    request = post(path, body)
    if want == "403":
        check = f"status=$({request} -o /dev/null -w '%{{http_code}}') && test \"$status\" = 403"
    else:
        check = f"{request} -w ' %{{http_code}}' | grep -F {shlex.quote(want)}"
    machine.wait_until_succeeds(check, timeout=60)


start_all()
agent.wait_for_unit("headscale.service")

standing = grant("agent", {"groups": ["dev"], "ask": {"critical": ["mail-write"]}})
visitor = grant("stranger")
set_policy(standing, visitor)
join(agent, "agent")
join(stranger, "stranger")

key = agent.succeed("hs-authkey tag:gate --reusable=false").strip()
server.succeed("install -m 0400 /dev/null /root/tskey", f"echo {key} >/root/tskey")
server.succeed("systemctl start mcp-gate")
gate = f"http://{agent.wait_until_succeeds('tailscale ip -4 mcp-gate').strip()}"

with subtest("a caller uses the groups of its grant only"):
    expect(agent, "/mcp/dev", CALL, "from hub 200")
    expect(agent, "/mcp/infra", CALL, "403")
    expect(agent, "/api/servers", CALL, "403")

with subtest("reach without rights gives nothing"):
    stranger.succeed(f"curl -fsS {gate}/healthz | grep -x ok")
    expect(stranger, "/mcp/dev", CALL, "403")

with subtest("a second grant opens a closed group, and its end closes the session"):
    expect(agent, "/mcp/mail-write", LIST, "from hub 200")
    expect(agent, "/mcp/mail-write", CALL, "NOT RUN: mail-write is closed")
    set_policy(standing, visitor, grant("agent", {"groups": ["mail-write"]}))
    expect(agent, "/mcp/mail-write", CALL, "from hub 200")
    set_policy(standing, visitor)
    expect(agent, "/mcp/mail-write", CALL, "NOT RUN: mail-write is closed")

with subtest("a typo in one grant refuses its caller everything, and is counted"):
    set_policy(standing, visitor, grant("agent", {"group": ["infra"]}))
    expect(agent, "/mcp/dev", CALL, "403")
    server.succeed(
        "curl -fsS 127.0.0.1:63484/metrics"
        " | grep -E '^mcp_gate_requests_total.*outcome=\"unknown\"} [1-9]'"
    )

with subtest("it comes back after a restart, with its single-use key spent"):
    set_policy(standing, visitor)
    server.succeed("systemctl restart mcp-gate")
    expect(agent, "/mcp/dev", CALL, "from hub 200")
    status = server.succeed("curl -sS -o /dev/null -w '%{http_code}' 127.0.0.1:63484/mcp/dev")
    assert status.strip() == "404", status
