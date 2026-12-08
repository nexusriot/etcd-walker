#!/usr/bin/env python3
"""Request-cost profile of the etcd-walker TUI against a real etcd.

Drives the real binary through tmux (like e2e.py) and, around each user
action, reads the server's own request counters — gRPC calls by method for
v3 (grpc_server_started_total), HTTP requests by method for v2
(etcd_http_received_total) — so the numbers are what the cluster actually
served, independent of client internals. Use it to compare two builds:

    python3 perf.py --bin ./etcd-walker.old --json old.json
    python3 perf.py --bin ./etcd-walker     --json new.json --compare old.json

Point it at an etcd that nothing else talks to (no health-check sidecar):
the counters are cluster-wide. EW_PERF_V3 / EW_PERF_V2 give host:port
(defaults 127.0.0.1:52379 / 127.0.0.1:62379); the keyspace is wiped.
"""
import argparse, json, os, re, shlex, subprocess, sys, time, urllib.request, urllib.parse

V3 = os.environ.get("EW_PERF_V3", "127.0.0.1:52379")
V2 = os.environ.get("EW_PERF_V2", "127.0.0.1:62379")
SOCK = os.environ.get("EW_PERF_TMUX", "ew-perf")
STATE = os.environ.get("EW_STATE_DIR", "/tmp/ew-perf-state")


def sh(cmd, check=True):
    r = subprocess.run(cmd, shell=True, capture_output=True, text=True)
    if check and r.returncode != 0:
        raise RuntimeError(f"{cmd!r}: {r.stdout}{r.stderr}")
    return r.stdout


def counts(ep):
    """Requests the server has started, by method."""
    body = urllib.request.urlopen(f"http://{ep}/metrics", timeout=10).read().decode()
    out = {}
    for line in body.splitlines():
        m = re.match(r'^grpc_server_started_total\{[^}]*grpc_method="([^"]+)"[^}]*\} (\S+)$', line)
        if not m:
            m = re.match(r'^etcd_http_received_total\{method="([^"]+)"\} (\S+)$', line)
        if m:
            out[m.group(1)] = out.get(m.group(1), 0) + int(float(m.group(2)))
    return out


def delta(a, b):
    return {k: b.get(k, 0) - a.get(k, 0) for k in set(a) | set(b) if b.get(k, 0) - a.get(k, 0) > 0}


# ---- seeding through the gateway / v2 API (counted before each snapshot) ---

def v3call(path, body):
    req = urllib.request.Request(f"http://{V3}/v3/{path}", data=json.dumps(body).encode(), method="POST")
    return json.loads(urllib.request.urlopen(req, timeout=30).read() or b"{}")


def b64(s):
    import base64
    return base64.b64encode(s.encode()).decode()


def v3wipe():
    v3call("kv/deleterange", {"key": b64("\0"), "range_end": b64("\0")})


def v3put(k, v, lease=None):
    body = {"key": b64(k), "value": b64(v)}
    if lease:
        body["lease"] = lease
    v3call("kv/put", body)


def v3bulk(items):
    """Seed many keys in transactions of 100 (not what is being measured)."""
    items = list(items.items())
    for i in range(0, len(items), 100):
        ops = [{"request_put": {"key": b64(k), "value": b64(v)}} for k, v in items[i:i + 100]]
        v3call("kv/txn", {"success": ops})


def v2wipe():
    r = json.loads(urllib.request.urlopen(f"http://{V2}/v2/keys/", timeout=10).read())
    for n in r.get("node", {}).get("nodes", []) or []:
        q = "?recursive=true&dir=true" if n.get("dir") else ""
        urllib.request.urlopen(urllib.request.Request(f"http://{V2}/v2/keys{n['key']}{q}", method="DELETE"), timeout=10)


def v2put(k, v):
    data = urllib.parse.urlencode({"value": v}).encode()
    req = urllib.request.Request(f"http://{V2}/v2/keys{urllib.parse.quote(k)}", data=data, method="PUT")
    req.add_header("Content-Type", "application/x-www-form-urlencoded")
    urllib.request.urlopen(req, timeout=10).read()


# ---- tmux ------------------------------------------------------------------

class TUI:
    def __init__(self, binary, args, w=200, h=50):
        os.makedirs(STATE, exist_ok=True)
        sh(f"tmux -L {SOCK} kill-session -t p 2>/dev/null", check=False)
        cmd = f"ETCD_WALKER_STATE_DIR={STATE} {binary} -config /nonexistent {args} 2>{STATE}/stderr"
        sh(f"tmux -L {SOCK} new-session -d -s p -x {w} -y {h} {shlex.quote(cmd)}")

    def keys(self, *ks, delay=0.3):
        for k in ks:
            if k.startswith("lit:"):
                sh(f"tmux -L {SOCK} send-keys -t p -l -- {shlex.quote(k[4:])}")
            else:
                sh(f"tmux -L {SOCK} send-keys -t p {k}")
            time.sleep(delay)

    def screen(self):
        return sh(f"tmux -L {SOCK} capture-pane -p -t p", check=False)

    def wait(self, text, timeout=30, absent=False):
        end = time.time() + timeout
        while time.time() < end:
            if (text in self.screen()) != absent:
                return
            time.sleep(0.05)
        raise AssertionError(f"never saw {text!r}:\n{self.screen()}")

    def stop(self):
        sh(f"tmux -L {SOCK} send-keys -t p C-q", check=False)
        time.sleep(0.5)
        sh(f"tmux -L {SOCK} kill-session -t p 2>/dev/null", check=False)


def settle(ep, quiet=1.5, limit=20):
    """Wait until the server's counters stop moving (in-flight work done)."""
    last, still, end = counts(ep), time.time(), time.time() + limit
    while time.time() < end:
        time.sleep(0.25)
        cur = counts(ep)
        if cur != last:
            last, still = cur, time.time()
        elif time.time() - still >= quiet:
            return cur
    return last


# ---- scenarios -------------------------------------------------------------
# Each returns (requests by method, seconds) for the measured action only.

def measured(ep, fn):
    before = settle(ep)
    t0 = time.time()
    fn()
    took = time.time() - t0
    return delta(before, settle(ep)), took


def sc_startup(binary, proto, ep):
    """Launch at a root with 20 dirs and 20 keys until the listing shows."""
    if proto == "v3":
        v3wipe(); v3bulk({f"/d{i:02d}/x": "1" for i in range(20)} | {f"/k{i:02d}": "v" for i in range(20)})
    else:
        v2wipe(); [v2put(f"/d{i:02d}/x", "1") or v2put(f"/k{i:02d}", "v") for i in range(20)]
    holder = {}
    def run():
        holder["t"] = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto}")
        holder["t"].wait("k19")
    try:
        return measured(ep, run)
    finally:
        holder["t"].stop()


def sc_cursor(binary, proto, ep):
    """Move the cursor down over 20 keys (each focus refreshes the details)."""
    if proto == "v3":
        v3wipe(); v3bulk({f"/k{i:02d}": "v" * 50 for i in range(30)})
    else:
        v2wipe(); [v2put(f"/k{i:02d}", "v" * 50) for i in range(30)]
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto}")
    try:
        t.wait("k29")
        t.keys("Home", delay=1)
        return measured(ep, lambda: (t.keys(*["Down"] * 20, delay=0.15), t.wait("/k19")))
    finally:
        t.stop()


def sc_cursor_burst(binary, proto, ep):
    """20 Down presses sent at once (key auto-repeat): how many reads?"""
    if proto == "v3":
        v3wipe(); v3bulk({f"/k{i:02d}": "v" for i in range(30)})
    else:
        v2wipe(); [v2put(f"/k{i:02d}", "v") for i in range(30)]
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto}")
    try:
        t.wait("k29")
        t.keys("Home", delay=1)
        def burst():
            sh(f"tmux -L {SOCK} send-keys -t p " + " ".join(["Down"] * 20))
            t.wait("Full path: /k19")
        return measured(ep, burst)
    finally:
        t.stop()


def sc_live_idle(binary, proto, ep, dual=False):
    """20 s of live mode with nothing changing."""
    if proto == "v3":
        v3wipe(); v3put("/a", "1")
    else:
        v2wipe(); v2put("/a", "1")
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto} -live" + (" -dual" if dual else ""))
    try:
        t.wait("● LIVE")
        time.sleep(2)
        return measured(ep, lambda: time.sleep(20))
    finally:
        t.stop()


def sc_live_change(binary, proto, ep):
    """One external write under a live, focused listing: the refresh cost."""
    if proto == "v3":
        v3wipe(); v3bulk({f"/k{i:02d}": "v" for i in range(10)})
    else:
        v2wipe(); [v2put(f"/k{i:02d}", "v") for i in range(10)]
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto} -live")
    try:
        t.wait("● LIVE"); t.wait("k09")
        t.keys("Down", "Down", delay=0.5)
        time.sleep(2)
        before = settle(ep)
        (v3put if proto == "v3" else v2put)("/new", "x")
        t.wait("new")
        after = settle(ep)
        d = delta(before, after)
        # The seeding write itself is not the walker's.
        key = "Put" if proto == "v3" else "PUT"
        d[key] = d.get(key, 0) - 1
        return {k: v for k, v in d.items() if v > 0}, 0.0
    finally:
        t.stop()


def sc_history(binary, proto, ep):
    if proto != "v3":
        return None
    v3wipe()
    for i in range(60):
        v3put("/h", f"v{i + 1}")
        v3put("/noise", f"n{i}")
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol v3")
    try:
        t.wait("noise")
        t.keys("C-j"); t.keys("lit:/h"); t.keys("Enter", delay=1)
        t.wait("Full path: /h")
        res = measured(ep, lambda: (t.keys("C-v", delay=0.1), t.wait("v60")))
        return res
    finally:
        t.stop()


def sc_big_dir(binary, proto, ep):
    """Enter a 2000-key directory and jump to its end."""
    if proto == "v3":
        v3wipe(); v3bulk({f"/big/k{i:04d}": "x" for i in range(2000)})
    else:
        return None
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto}")
    try:
        t.wait("big/")
        def go():
            t.keys("C-j"); t.keys("lit:/big/"); t.keys("Enter", delay=0.2)
            t.wait("[ /big/ ]")
            t.keys("End", delay=0.2)
            t.wait("k1999")
        return measured(ep, go)
    finally:
        t.stop()


SCENARIOS = [
    ("startup", sc_startup),
    ("cursor-20", sc_cursor),
    ("cursor-burst-20", sc_cursor_burst),
    ("live-idle-20s", sc_live_idle),
    ("live-idle-20s-dual", lambda b, p, e: sc_live_idle(b, p, e, dual=True)),
    ("live-one-change", sc_live_change),
    ("history-60", sc_history),
    ("big-dir-2000", sc_big_dir),
]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", required=True)
    ap.add_argument("--json")
    ap.add_argument("--compare")
    ap.add_argument("--proto", default="v3,v2")
    ap.add_argument("filters", nargs="*")
    a = ap.parse_args()
    results = {}
    for proto in a.proto.split(","):
        ep = V3 if proto == "v3" else V2
        for name, fn in SCENARIOS:
            if a.filters and not any(f in name for f in a.filters):
                continue
            r = fn(os.path.abspath(a.bin), proto, ep)
            if r is None:
                continue
            d, took = r
            results[f"{proto}/{name}"] = {"requests": d, "total": sum(d.values()), "seconds": round(took, 2)}
            print(f"{proto}/{name:22s} {sum(d.values()):5d} req  {took:6.2f}s  {dict(sorted(d.items()))}", flush=True)
    if a.json:
        json.dump(results, open(a.json, "w"), indent=1, sort_keys=True)
    if a.compare:
        old = json.load(open(a.compare))
        print(f"\n{'scenario':32s} {'before':>8s} {'after':>8s} {'Δ req':>7s}   {'before s':>8s} {'after s':>8s}")
        for k in sorted(set(old) | set(results)):
            o, n = old.get(k), results.get(k)
            if not o or not n:
                continue
            print(f"{k:32s} {o['total']:8d} {n['total']:8d} {n['total'] - o['total']:+7d}   {o['seconds']:8.2f} {n['seconds']:8.2f}")


if __name__ == "__main__":
    main()
