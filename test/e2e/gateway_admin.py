"""gateway_admin.py: the statefs side of the gateway's kind e2e (gateway.sh).

Unlike admin.py, which works in one tenant, this works in several, because
the gateway serves several organizations. Every verb names its tenant:

    python -I gateway_admin.py <state dir> <port> tenant <slug> <display name>
        make the tenant with its first admin "admin" (the operator door: the
        CLUSTER_TOKEN of the rig's secrets.env); the password is kept in
        <state dir>/gw/<slug>.admin.pw
    python -I gateway_admin.py <state dir> <port> account <slug> <display name>
        make a SELF-SERVICE tenant the way statefs.io makes one: a person
        signs up at the rig's mock identity provider (the console's code
        flow, redeemed at the directory's POST /auth/oidc/code), gets an
        account (POST /api/v1/account) and creates the organization (POST
        /api/v1/account/tenants), of which the account is the admin. The
        person's username and password are kept in
        <state dir>/gw/<slug>.account.json; every later verb on <slug> signs
        that person in again and exchanges the id_token for an acting token
        in <slug> (POST /auth/token), an account session
    python -I gateway_admin.py <state dir> <port> person <slug> <user>
        seat a person with a password (kept in <state dir>/gw/<slug>.<user>.pw)
    python -I gateway_admin.py <state dir> <port> token <slug> <user>
        print the acting token of that user (an admin's, or a member's)
    python -I gateway_admin.py <state dir> <port> claims <slug> <user>
        print the claims of that user's acting token as JSON
    python -I gateway_admin.py <state dir> <port> conversation <slug> <name>
    python -I gateway_admin.py <state dir> <port> grant <slug> <conversation> <user>
    python -I gateway_admin.py <state dir> <port> ungrant <slug> <conversation> <user>
    python -I gateway_admin.py <state dir> <port> post <slug> <conversation> '<json>'
    python -I gateway_admin.py <state dir> <port> rows <slug> <conversation>
    python -I gateway_admin.py <state dir> <port> journal <slug> <team id>

Run it with the rig's own Python (.statefs/<name>/venv/bin/python), which
has statefs_client. The rig's names (*.statefs.localhost) resolve to
127.0.0.1 inside this process only.
"""
import base64
import hashlib
import json
import os
import secrets
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

_getaddrinfo = socket.getaddrinfo


def _resolve_demo_names(host, *args, **kwargs):
    if isinstance(host, str) and host.endswith(".statefs.localhost"):
        host = "127.0.0.1"
    return _getaddrinfo(host, *args, **kwargs)


socket.getaddrinfo = _resolve_demo_names

from statefs_client import Client  # noqa: E402  (after the resolver above)


def dirurl(port):
    return "http://directory.statefs.localhost" + ("" if port == "80" else f":{port}")


def secrets_of(state):
    return dict(line.strip().split("=", 1) for line in open(f"{state}/secrets.env") if "=" in line and not line.startswith("#"))


def admin_of(slug):
    """The admin of a tenant: the rig's tenant demo has "admin"; a tenant made here has
    "<slug>-admin" (a username is global: "admin" is taken)."""
    return "admin" if slug == "demo" else f"{slug}-admin"


def pwfile(state, slug, user):
    os.makedirs(f"{state}/gw", exist_ok=True)
    return f"{state}/gw/{slug}.{user}.pw"


def keep_password(state, slug, user):
    path = pwfile(state, slug, user)
    if os.path.exists(path):
        return open(path).read().strip()
    pw = secrets.token_urlsafe(18)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(pw + "\n")
    return pw


def as_user(state, port, slug, user):
    if os.path.exists(accountfile(state, slug)):
        # GW_ADMIN=2 acts as the second admin, so that the first admin (the
        # sponsor) does not sign in: a sign-in is what ends a pause.
        who = "2" if os.environ.get("GW_ADMIN") == "2" and os.path.exists(accountfile(state, slug, "2")) else ""
        return Client(dirurl(port), token=account_token(state, port, slug, who))
    pw = open(pwfile(state, slug, user)).read().strip()
    return Client(dirurl(port), username=user, password=pw, tenant=slug)


# ---- a self-service tenant, through the account flow and the mock provider ----

def origin(port, host):
    return f"http://{host}.statefs.localhost" + ("" if port == "80" else f":{port}")


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


_http = urllib.request.build_opener(_NoRedirect)


def http(method, url, bearer=None, json_body=None, form=None):
    """Answers (status, headers, parsed JSON or {}); never follows a redirect."""
    headers, data = {}, None
    if json_body is not None:
        data, headers["Content-Type"] = json.dumps(json_body).encode(), "application/json"
    elif form is not None:
        data, headers["Content-Type"] = urllib.parse.urlencode(form).encode(), "application/x-www-form-urlencoded"
    if bearer:
        headers["Authorization"] = "Bearer " + bearer
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with _http.open(req, timeout=30) as resp:
            status, hdrs, raw = resp.status, resp.headers, resp.read()
    except urllib.error.HTTPError as e:
        status, hdrs, raw = e.code, e.headers, e.read()
    try:
        body = json.loads(raw) if raw else {}
    except ValueError:
        body = {}
    return status, hdrs, body


def b64url(raw):
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


class Retryable(Exception):
    """A failure that a new try may cure: a timeout, a refused connection, a 502, 503 or 504."""


def id_token_of(port, page, fields, tries=5):
    """The console's sign-in, with retries. The directory and the mock provider
    restart in the middle of a run (rig_sponsor_idle), and a request then times
    out (run 49046764629). A try that times out, cannot connect or gets 502,
    503 or 504 is made again, up to `tries` times with a growing wait, from the
    start: a code is single use, so every try asks the provider for a fresh
    one. The timeout of each request stays 30 s."""
    last = None
    for attempt in range(tries):
        if attempt:
            time.sleep(min(2 ** attempt, 20))
        # A sign-up that timed out may have made the user: the next try signs in.
        use = "/authorize" if attempt and page == "/signup" else page
        use_fields = {k: fields[k] for k in ("username", "password")} if use != page else fields
        try:
            return _id_token_once(port, use, use_fields)
        except (Retryable, TimeoutError, ConnectionError, urllib.error.URLError, OSError) as e:
            last = e
            print(f"sign-in try {attempt + 1} of {tries} failed: {type(e).__name__}: {e}", file=sys.stderr)
    raise SystemExit(f"the sign-in failed after {tries} tries: {last}")


def _id_token_once(port, page, fields):
    """One try: the mock provider's page (code + PKCE), then the code redeemed at
    the directory's POST /auth/oidc/code through home's origin. Answers the id_token."""
    home, idp = origin(port, "home"), origin(port, "idp")
    verifier = b64url(secrets.token_bytes(48))
    params = {"response_type": "code", "client_id": "statefs", "redirect_uri": home + "/sso/callback", "scope": "openid",
              "state": secrets.token_urlsafe(12), "nonce": secrets.token_urlsafe(12), "code_challenge_method": "S256",
              "code_challenge": b64url(hashlib.sha256(verifier.encode()).digest())}
    status, headers, _ = http("POST", idp + page, form={**params, **fields})
    location = headers.get("Location", "") if headers else ""
    if status in (502, 503, 504):
        raise Retryable(f"the mock provider's {page} answered HTTP {status}")
    if status != 302 or not location.startswith(params["redirect_uri"] + "?"):
        raise SystemExit(f"the mock provider's {page} did not redirect (HTTP {status})")
    code = urllib.parse.parse_qs(urllib.parse.urlparse(location).query)["code"][0]
    status, _, out = http("POST", home + "/auth/oidc/code", json_body={
        "issuer": idp, "client_id": "statefs", "code": code, "code_verifier": verifier,
        "redirect_uri": params["redirect_uri"], "nonce": params["nonce"]})
    if status in (502, 503, 504):
        raise Retryable(f"POST /auth/oidc/code answered HTTP {status}")
    if status >= 500 or not out.get("id_token"):
        raise SystemExit(f"POST /auth/oidc/code answered HTTP {status} {out.get('code', '')}")
    return out["id_token"]


def idp_ready(port):
    """One full code exchange (a throwaway sign-up at the mock provider, its code
    redeemed at the directory), with no retry: the caller polls. Answers 0 when it works."""
    user = f"probe-{secrets.token_hex(4)}"
    try:
        _id_token_once(port, "/signup", {"username": user, "password": secrets.token_urlsafe(12), "email": f"{user}@gw-e2e.example.test"})
    except (Retryable, TimeoutError, ConnectionError, urllib.error.URLError, OSError, SystemExit) as e:
        print(f"the sign-in is not ready: {type(e).__name__}: {e}", file=sys.stderr)
        return 1
    return 0


def accountfile(state, slug, who=""):
    os.makedirs(f"{state}/gw", exist_ok=True)
    return f"{state}/gw/{slug}{who}.account.json"


def account_token(state, port, slug, who=""):
    """Signs the account's person in again and answers an acting token in slug.
    who "" is the account that made the tenant; "2" is the second admin."""
    acct = json.load(open(accountfile(state, slug, who)))
    tok = id_token_of(port, "/authorize", {"username": acct["username"], "password": acct["password"]})
    status, _, out = http("POST", origin(port, "home") + "/auth/token", json_body={"id_token": tok, "tenant": slug})
    if status != 200 or not out.get("token"):
        raise SystemExit(f"the account's exchange into {slug} answered HTTP {status} {out.get('code', '')}")
    return out["token"]


def account(state, port, slug, display):
    """Make the self-service tenant slug, as statefs.io does: sign up, account, tenant."""
    path = accountfile(state, slug)
    home = origin(port, "home")
    if os.path.exists(path):
        print(f"self-service tenant {slug} exists (account {json.load(open(path))['username']})")
        return 0
    user, pw = f"{slug}-owner-{secrets.token_hex(3)}", secrets.token_urlsafe(18)
    tok = id_token_of(port, "/signup", {"username": user, "password": pw, "email": f"{user}@gw-e2e.example.test"})
    status, _, acct = http("POST", home + "/api/v1/account", bearer=tok)
    if status != 200 or acct.get("exists") is not True:
        print(f"POST /api/v1/account answered HTTP {status} {acct}", file=sys.stderr)
        return 1
    status, _, made = http("POST", home + "/api/v1/account/tenants", bearer=tok, json_body={"display_name": display, "slug": slug})
    if status != 201:
        print(f"POST /api/v1/account/tenants answered HTTP {status} {made}", file=sys.stderr)
        return 1
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump({"username": user, "password": pw, "account": acct.get("username")}, f)
    print(f"self-service tenant {slug}: made by the account {acct.get('username')} (signed up as {user} at the mock provider)")
    return 0


def second_admin(state, port, slug, who="2", admin=True):
    """A second admin of the self-service tenant slug: the first account's admin
    seat mints a person invitation (admin), a second person signs up at the mock
    provider, gets an account and redeems it. Its acting token: token <slug> admin2.
    With admin False the person is not an admin (plain_member)."""
    path = accountfile(state, slug, who)
    if os.path.exists(path):
        print(f"{slug} has the person {who} ({json.load(open(path))['username']})")
        return 0
    home = origin(port, "home")
    first = account_token(state, port, slug)
    status, _, out = http("POST", dirurl(port) + "/api/v1/tenant/person-invitations", bearer=first, json_body={"admin": admin})
    if status not in (200, 201) or not out.get("token"):
        print(f"minting the invitation answered HTTP {status} {out}", file=sys.stderr)
        return 1
    user, pw = f"{slug}-person{who}-{secrets.token_hex(3)}", secrets.token_urlsafe(18)
    tok = id_token_of(port, "/signup", {"username": user, "password": pw, "email": f"{user}@gw-e2e.example.test"})
    status, _, acct = http("POST", home + "/api/v1/account", bearer=tok)
    if status != 200 or acct.get("exists") is not True:
        print(f"POST /api/v1/account answered HTTP {status} {acct}", file=sys.stderr)
        return 1
    status, _, red = http("POST", home + "/api/v1/account/invitations/redeem", bearer=tok, json_body={"token": out["token"]})
    if status not in (200, 201):
        print(f"redeeming the invitation answered HTTP {status} {red}", file=sys.stderr)
        return 1
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump({"username": user, "password": pw, "account": acct.get("username")}, f)
    print(f"{slug}: {'a second admin' if admin else 'a person who is not an admin'}, the account {acct.get('username')}")
    return 0


def plain_member(state, port, slug):
    """A person of the self-service tenant slug who is not an admin, invited as
    second_admin's. Their acting token: token <slug> member."""
    return second_admin(state, port, slug, "3", False)


def ns_of(c, name):
    found = sorted(m["namespace"] for m in c.find_by_name(name) if m.get("display_name") == name)
    if not found:
        raise SystemExit(f"no namespace named {name}")
    return found[0]


def tenant(state, port, slug, display):
    """Make the tenant with its admin. A tenant that exists with an admin whose
    password this script does not hold (a leftover of an earlier run) is deleted
    and made again: the rig is this script's own."""
    pw = keep_password(state, slug, admin_of(slug))
    op = Client(dirurl(port), cluster_token=secrets_of(state)["CLUSTER_TOKEN"])
    body = {"slug": slug, "display_name": display, "admin": {"username": admin_of(slug), "password": pw}}
    r = op._request("POST", dirurl(port), "/api/v1/cluster/tenants", json=body)
    if r.status_code == 409:
        try:
            as_user(state, port, slug, admin_of(slug)).token
            print(f"tenant {slug} exists, with admin {admin_of(slug)}")
            return 0
        except Exception:
            d = op._request("DELETE", dirurl(port), f"/api/v1/cluster/tenants/{slug}")
            if d.status_code not in (200, 204):
                print(f"deleting the leftover tenant {slug} failed: HTTP {d.status_code} {d.text[:200]}", file=sys.stderr)
                return 1
            r = op._request("POST", dirurl(port), "/api/v1/cluster/tenants", json=body)
    if r.status_code not in (200, 201):
        print(f"creating tenant {slug} failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"tenant {slug} with admin {admin_of(slug)}")
    return 0


def person(state, port, slug, user):
    pw = keep_password(state, slug, user)
    c = as_user(state, port, slug, admin_of(slug))
    r = c._request("POST", dirurl(port), "/api/v1/tenant/members", json={"username": user, "kind": "person", "password": pw})
    if r.status_code not in (200, 201, 409):
        print(f"seating {user} failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"person {user} in {slug}")
    return 0


def token(state, port, slug, user):
    if user in ("admin2", "member"):
        print(account_token(state, port, slug, "2" if user == "admin2" else "3"))
        return 0
    if os.path.exists(accountfile(state, slug)) and user == "admin":
        print(account_token(state, port, slug))
        return 0
    if user == "admin":
        user = admin_of(slug)
    print(as_user(state, port, slug, user).token)
    return 0


def claims(state, port, slug, user):
    """Print the claims of the user's acting token (the payload, as the directory made it)."""
    if os.path.exists(accountfile(state, slug)) and user == "admin":
        payload = account_token(state, port, slug).split(".")[1]
        print(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)).decode())
        return 0
    if user == "admin":
        user = admin_of(slug)
    payload = as_user(state, port, slug, user).token.split(".")[1]
    print(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)).decode())
    return 0


def conversation(state, port, slug, name):
    c = as_user(state, port, slug, admin_of(slug))
    if not [m for m in c.find_by_name(name) if m.get("display_name") == name]:
        c.create_namespace(display_name=name, scope={"kind": "conversation", "source": "statefs-slack-gateway-e2e"})
    print(ns_of(c, name))
    return 0


def grant(state, port, slug, name, user):
    c = as_user(state, port, slug, admin_of(slug))
    r = c._request("POST", dirurl(port), "/api/v1/tenant/grants", json={"username": user, "namespace": ns_of(c, name), "access": "write"})
    if r.status_code not in (200, 201, 409):
        print(f"grant failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"granted write on {name} to {user}")
    return 0


def ungrant(state, port, slug, name, user):
    c = as_user(state, port, slug, admin_of(slug))
    r = c._request("DELETE", dirurl(port), f"/api/v1/tenant/grants?username={user}&namespace={ns_of(c, name)}")
    if r.status_code != 200:
        print(f"ungrant failed: HTTP {r.status_code} {r.text[:200]}", file=sys.stderr)
        return 1
    print(f"took the grants on {name} from {user}")
    return 0


def post(state, port, slug, name, body):
    c = as_user(state, port, slug, admin_of(slug))
    c.append(ns_of(c, name), [json.loads(body)])
    return 0


def rows(state, port, slug, name):
    c = as_user(state, port, slug, admin_of(slug))
    for rec in c.scan(ns_of(c, name)):
        print(json.dumps(rec, sort_keys=True))
    return 0


def journal(state, port, slug, team):
    return rows(state, port, slug, f"statefs-slack/{team}/journal")


def main():
    state, port, verb, *args = sys.argv[1:]
    verbs = {
        "tenant": tenant, "account": account, "second_admin": second_admin, "plain_member": plain_member, "person": person, "token": token, "claims": claims, "conversation": conversation, "grant": grant,
        "ungrant": ungrant, "post": post, "rows": rows, "journal": journal,
        "idp_ready": lambda state, port: idp_ready(port),
    }
    if verb not in verbs:
        print(f"unknown verb {verb}", file=sys.stderr)
        return 2
    return verbs[verb](state, port, *args)


if __name__ == "__main__":
    sys.exit(main())
