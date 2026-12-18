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
        if not m:
            # Bytes the server sent to gRPC clients (v3): what an action
            # transfers, not just how many requests it makes. Keys starting
            # with "_" are reported apart from the request totals.
            m = re.match(r'^etcd_network_client_grpc_sent_bytes_total(?:\{[^}]*\})? (\S+)$', line)
            if m:
                out["_bytes_out"] = out.get("_bytes_out", 0) + int(float(m.group(1)))
            continue
        if m:
            out[m.group(1)] = out.get(m.group(1), 0) + int(float(m.group(2)))
    return out


LATENCY = 0


def set_latency(proto, ms):
    """Delay every packet the perf etcd container sends by ms (0 removes it).
    The container is EW_PERF_V3_CONTAINER / EW_PERF_V2_CONTAINER."""
    name = os.environ.get(f"EW_PERF_{proto.upper()}_CONTAINER", f"ewperf-{proto}")
    pid = sh(f"docker inspect -f '{{{{.State.Pid}}}}' {name}").strip()
    ns = f"nsenter -t {pid} -n"
    sh(f"{ns} tc qdisc del dev eth0 root 2>/dev/null", check=False)
    if ms:
        sh(f"{ns} tc qdisc add dev eth0 root netem delay {ms}ms")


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
        if LATENCY:
            timeout = max(timeout, 180)  # sequential round trips add up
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


# ---- actions: one user operation each, on a prepared tree -------------------

def _seed(proto, items):
    if proto == "v3":
        v3wipe(); v3bulk(items)
    else:
        v2wipe(); [v2put(k, v) for k, v in items.items()]


def _tree(n=200):
    return {f"/src/k{i:03d}": "x" * 20 for i in range(n)} | {f"/k{i:02d}": "v" for i in range(5)} | {"/seed": "s"}


def _open(binary, proto, ep, extra=""):
    t = TUI(binary, f"-host {ep.split(':')[0]} -port {ep.split(':')[1]} -protocol {proto} {extra}")
    t.wait("seed")
    return t


def _focus(t, name):
    """Cursor onto a row of the root listing by quick search."""
    t.keys("/", delay=0.3); t.keys(f"lit:{name}"); t.keys("Escape", delay=0.2); t.keys("Enter", delay=0.6)


def _action(binary, proto, ep, seed, prep, act, extra=""):
    _seed(proto, seed)
    t = _open(binary, proto, ep, extra)
    try:
        prep(t)
        time.sleep(0.5)
        return measured(ep, lambda: act(t))
    finally:
        t.stop()


def sc_focus_dir(binary, proto, ep):
    """Cursor onto a directory holding 3000 keys: the details pane's child
    summary. Its cost used to grow with the subtree (v3 listed every key)."""
    seed = {f"/big/sub{i % 40:02d}/a-rather-long-key-name-{i:06d}": "v" for i in range(3000)} | {"/seed": "s"}
    def prep(t):
        t.keys("End", delay=1.0)                # onto "seed", away from big/
    def act(t):
        t.keys("Home", delay=0.3)               # [..]
        t.keys("Down", delay=0.3)               # big/
        t.wait("Directory info")
    return _action(binary, proto, ep, seed, prep, act)


def sc_jump(binary, proto, ep):
    def act(t):
        t.keys("C-j"); t.keys("lit:/src/k150"); t.keys("Enter", delay=0.2)
        t.wait("Full path: /src/k150")
    return _action(binary, proto, ep, _tree(), lambda t: None, act)


def sc_edit_save(binary, proto, ep):
    def act(t):
        t.keys("C-e", delay=0.2); t.wait("Edit (multiline)")
        t.keys("End"); t.keys("lit:+e"); t.keys("C-s", delay=0.2)
        t.wait("Edit (multiline)", absent=True); t.wait("seed")
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "seed"), act)


def sc_set_ttl(binary, proto, ep):
    def act(t):
        t.keys("C-t", delay=0.3); t.keys("lit:600"); t.keys("Tab", "Enter", delay=0.3)
        end = time.time() + 30
        while not re.search(r"\((600|59\d)s\)", t.screen()):
            assert time.time() < end, "TTL never shown:\n" + t.screen()
            time.sleep(0.05)
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "seed"), act)


def sc_create(binary, proto, ep):
    def act(t):
        t.keys("C-n", delay=0.3); t.keys("lit:newkey"); t.keys("Tab"); t.keys("lit:nv")
        t.keys("Tab", "Tab", "Enter", delay=0.3); t.wait("newkey")
    return _action(binary, proto, ep, _tree(), lambda t: None, act)


def sc_rename_key(binary, proto, ep):
    def act(t):
        t.keys("C-r", delay=0.3); t.keys("C-u"); t.keys("lit:seed2"); t.keys("Tab", "Enter", delay=0.3)
        t.wait("seed2")
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "seed"), act)


def sc_rename_dir(binary, proto, ep):
    def act(t):
        t.keys("C-r", delay=0.3); t.keys("C-u"); t.keys("lit:dst"); t.keys("Tab", "Enter", delay=0.3)
        t.wait("dst/")
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "src/"), act)


def sc_copy_dir(binary, proto, ep):
    def act(t):
        t.keys("C-d", delay=0.3); t.keys("Tab", "Enter", delay=0.3); t.wait("src-copy/")
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "src/"), act)


def sc_delete_dir(binary, proto, ep):
    def act(t):
        t.keys("DC", delay=0.3); t.keys("lit:src"); t.keys("Enter", delay=0.3)
        t.wait("Undo snapshot")
    return _action(binary, proto, ep, _tree(), lambda t: _focus(t, "src/"), act)


def sc_find(binary, proto, ep):
    def act(t):
        t.keys("C-f", delay=0.3); t.keys("lit:k15"); t.keys("Tab", "Tab", "Enter", delay=0.3)
        t.wait("matches for")
    return _action(binary, proto, ep, _tree(), lambda t: None, act)


def sc_export(binary, proto, ep):
    path = os.path.join(STATE, "perf-export.json")
    def act(t):
        if os.path.exists(path):
            os.remove(path)
        t.keys("C-w", delay=0.3); t.keys("C-u"); t.keys(f"lit:{path}"); t.keys("Enter", delay=0.3)
        t.wait("Exported")
    return _action(binary, proto, ep, _tree(), lambda t: None, act)


def sc_timetravel(binary, proto, ep):
    if proto != "v3":
        return None
    def act(t):
        t.keys("C-g", delay=0.3); t.keys("lit:-1"); t.keys("Enter", delay=0.3); t.wait("@ rev")
    return _action(binary, proto, ep, _tree(), lambda t: None, act)


def sc_cross_copy(binary, proto, ep):
    def prep(t):
        t.keys("Tab", delay=0.3)
        t.keys("C-j"); t.keys("lit:/src/"); t.keys("Enter", delay=0.6)
        t.keys("Tab", delay=0.3)
        _focus(t, "seed")
    def act(t):
        t.keys("F5", delay=0.3); t.wait("Copied")
    return _action(binary, proto, ep, _tree(), prep, act, extra="-dual")


SCENARIOS = [
    ("startup", sc_startup),
    ("cursor-20", sc_cursor),
    ("cursor-burst-20", sc_cursor_burst),
    ("live-idle-20s", sc_live_idle),
    ("live-idle-20s-dual", lambda b, p, e: sc_live_idle(b, p, e, dual=True)),
    ("live-one-change", sc_live_change),
    ("history-60", sc_history),
    ("big-dir-2000", sc_big_dir),
    ("focus-dir-3000", sc_focus_dir),
    ("jump", sc_jump),
    ("edit-save", sc_edit_save),
    ("set-ttl", sc_set_ttl),
    ("create-key", sc_create),
    ("rename-key", sc_rename_key),
    ("rename-dir-200", sc_rename_dir),
    ("copy-dir-200", sc_copy_dir),
    ("delete-dir-200", sc_delete_dir),
    ("find-200", sc_find),
    ("export-205", sc_export),
    ("timetravel", sc_timetravel),
    ("cross-copy-key", sc_cross_copy),
]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", required=True)
    ap.add_argument("--json")
    ap.add_argument("--compare")
    ap.add_argument("--proto", default="v3,v2")
    ap.add_argument("--latency", type=int, default=0,
                    help="add this many ms to every response of the perf etcd containers "
                         "(tc netem in their network namespace; needs root). Request counts do "
                         "not change with latency, wall time does: this is what shows "
                         "round trips that run one after another")
    ap.add_argument("filters", nargs="*")
    a = ap.parse_args()
    global LATENCY
    LATENCY = a.latency
    results = {}
    for proto in a.proto.split(","):
        ep = V3 if proto == "v3" else V2
        if a.latency:
            set_latency(proto, a.latency)
        for name, fn in SCENARIOS:
            if a.filters and not any(f in name for f in a.filters):
                continue
            try:
                r = fn(os.path.abspath(a.bin), proto, ep)
            except Exception as e:  # one broken scenario must not hide the rest
                print(f"{proto}/{name:22s} ERROR {str(e).splitlines()[0][:150]}", flush=True)
                sh(f"tmux -L {SOCK} kill-server 2>/dev/null", check=False)
                continue
            if r is None:
                continue
            d, took = r
            bytes_out = d.pop("_bytes_out", None)
            results[f"{proto}/{name}"] = {"requests": d, "total": sum(d.values()), "seconds": round(took, 2), "bytes_out": bytes_out}
            kb = f"{bytes_out / 1024:8.1f} KiB" if bytes_out is not None else " " * 12
            print(f"{proto}/{name:22s} {sum(d.values()):5d} req  {took:6.2f}s {kb}  {dict(sorted(d.items()))}", flush=True)
    if a.latency:
        for proto in a.proto.split(","):
            set_latency(proto, 0)
    if a.json:
        json.dump(results, open(a.json, "w"), indent=1, sort_keys=True)
    if a.compare:
        old = json.load(open(a.compare))
        def kib(r):
            b = r.get("bytes_out")
            return f"{b / 1024:9.1f}" if b is not None else f"{'-':>9s}"
        print(f"\n{'scenario':32s} {'before':>8s} {'after':>8s} {'Δ req':>7s}   {'before s':>8s} {'after s':>8s}   {'KiB before':>10s} {'KiB after':>10s}")
        for k in sorted(set(old) | set(results)):
            o, n = old.get(k), results.get(k)
            if not o or not n:
                continue
            print(f"{k:32s} {o['total']:8d} {n['total']:8d} {n['total'] - o['total']:+7d}   {o['seconds']:8.2f} {n['seconds']:8.2f}   {kib(o):>10s} {kib(n):>10s}")


if __name__ == "__main__":
    main()
