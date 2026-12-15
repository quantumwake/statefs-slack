"""admin.py: the statefs side of the kind e2e (test/e2e/run.sh).

Signs in to the statefs kind demo's tenant "demo" as its admin and does one
thing per call:

    python -I admin.py <state dir> <port> member <name>        add a service identity
    python -I admin.py <state dir> <port> mint <name>          print an enrollment URL
    python -I admin.py <state dir> <port> revoke-key <name>    delete every key of <name>
    python -I admin.py <state dir> <port> conversation <name>  make the conversation (when it is not there)
    python -I admin.py <state dir> <port> grant <conversation> <user>     grant write (a grant is one level: write includes read)
    python -I admin.py <state dir> <port> ungrant <conversation> <user>   take the grant away
    python -I admin.py <state dir> <port> post <conversation> '<json>'    append one parley-shaped row
    python -I admin.py <state dir> <port> rows <conversation>  print every row, one JSON object a line
    python -I admin.py <state dir> <port> journal <team id>    print the journal rows of the bridge

Run it with the demo's own Python (.statefs/<name>/venv/bin/python), which
has statefs_client. The demo's names (*.statefs.localhost) resolve to
127.0.0.1 inside this process only, as statefs deploy/kind/check.py does.
"""
import json
import socket
import sys

_getaddrinfo = socket.getaddrinfo


def _resolve_demo_names(host, *args, **kwargs):
    if isinstance(host, str) and host.endswith(".statefs.localhost"):
        host = "127.0.0.1"
    return _getaddrinfo(host, *args, **kwargs)


socket.getaddrinfo = _resolve_demo_names

from statefs_client import Client  # noqa: E402  (after the resolver above)


def admin(state: str, port: str) -> tuple:
    secrets = dict(line.strip().split("=", 1) for line in open(f"{state}/secrets.env") if "=" in line)
    url = "http://directory.statefs.localhost" + ("" if port == "80" else f":{port}")
    return Client(url, username="admin", password=secrets["ADMIN_PASSWORD"], tenant="demo"), url


def ns_of(c: Client, name: str) -> str:
    """The id of the namespace with exactly this display name."""
    found = sorted(m["namespace"] for m in c.find_by_name(name) if m.get("display_name") == name)
    if not found:
        raise SystemExit(f"no namespace named {name}")
    return found[0]


def member(c, url, name):
    r = c._request("POST", url, "/api/v1/tenant/members", json={"username": name, "kind": "service"})
    if r.status_code not in (200, 201, 409):
        print(f"adding {name} failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"member {name}")
    return 0


def mint(c, url, name):
    out = c._json(c._request("POST", url, "/api/v1/tenant/enroll-tokens", json={"username": name}))
    print(out["enroll_url"])
    return 0


def revoke_key(c, url, name):
    out = c._json(c._request("GET", url, f"/api/v1/tenant/authenticators?username={name}"))
    keys = [a for a in out["authenticators"] if a["kind"] == "public_key"]
    for a in keys:
        r = c._request("DELETE", url, f"/api/v1/tenant/authenticators/{a['id']}?username={name}")
        if r.status_code != 200:
            print(f"revoking {a['id']} failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
            return 1
    print(f"revoked {len(keys)} key(s) of {name}")
    return 0


def conversation(c, url, name):
    if not [m for m in c.find_by_name(name) if m.get("display_name") == name]:
        c.create_namespace(display_name=name, scope={"kind": "conversation", "source": "statefs-slack-e2e"})
    print(ns_of(c, name))
    return 0


def grant(c, url, name, user):
    r = c._request("POST", url, "/api/v1/tenant/grants",
                   json={"username": user, "namespace": ns_of(c, name), "access": "write"})
    if r.status_code not in (200, 201, 409):
        print(f"grant failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"granted write (which includes read) on {name} to {user}")
    return 0


def ungrant(c, url, name, user):
    r = c._request("DELETE", url, f"/api/v1/tenant/grants?username={user}&namespace={ns_of(c, name)}")
    if r.status_code != 200:
        print(f"ungrant failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"took the grants on {name} from {user}")
    return 0


def post(c, url, name, body):
    c.append(ns_of(c, name), [json.loads(body)])
    return 0


def rows(c, url, name):
    for rec in c.scan(ns_of(c, name)):
        print(json.dumps(rec, sort_keys=True))
    return 0


def journal(c, url, team):
    for rec in c.scan(ns_of(c, f"statefs-slack/{team}/journal")):
        print(json.dumps(rec, sort_keys=True))
    return 0


def main():
    state, port, verb, *args = sys.argv[1:]
    c, url = admin(state, port)
    verbs = {
        "member": member, "mint": mint, "revoke-key": revoke_key, "conversation": conversation,
        "grant": grant, "ungrant": ungrant, "post": post, "rows": rows, "journal": journal,
    }
    if verb not in verbs:
        print(f"unknown verb {verb}", file=sys.stderr)
        return 2
    return verbs[verb](c, url, *args)


if __name__ == "__main__":
    sys.exit(main())
