#!/usr/bin/env python3
"""Spike 3: exec-relay ingress versus port publishing (ADR-0001 validation).

Measures 1 GiB stream throughput, per-message round trip on an established
connection, and connection setup time, for two paths:
  relay:   docker exec -i <ctr> socat STDIO TCP:127.0.0.1:<port>
  publish: -p 127.0.0.1:<host-port>:<port> via RootlessKit's port driver
Also proves that a --network none container keeps a loopback interface that
docker exec can reach. Only the dev rootless daemon is used.
"""
import os, socket, statistics, subprocess, sys, time

SOCK = os.environ.get("SMITH_TEST_DOCKER_HOST", f"unix:///run/user/{os.getuid()}/docker.sock")
IMAGE = os.environ.get("SPIKE_IMAGE", "smith-spike-stream:alpine")
GIB = 1 << 30
RUNS = int(os.environ.get("RUNS", "5"))


def docker(*args, check=True, capture=True, **kw):
    cmd = ["docker", "-H", SOCK, *args]
    return subprocess.run(cmd, check=check, capture_output=capture, text=True, **kw)


def run_container(*extra):
    cid = docker("run", "-d", "--rm", "--label", "smith.spike=1", *extra, IMAGE).stdout.strip()
    time.sleep(0.7)
    return cid


def read_all(read, total):
    got = 0
    while got < total:
        chunk = read(4 << 20)
        if not chunk:
            break
        got += len(chunk)
    return got


def relay_cmd(cid, port):
    return ["docker", "-H", SOCK, "exec", "-i", cid, "socat", "STDIO", f"TCP:127.0.0.1:{port}"]


def relay_stream(cid):
    # Unidirectional read: the relay side only consumes the server stream.
    cmd = ["docker", "-H", SOCK, "exec", "-i", cid, "socat", "-u", "TCP:127.0.0.1:2222", "STDOUT"]
    t0 = time.perf_counter()
    p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE)
    got = read_all(p.stdout.read, GIB)
    p.wait()
    dt = time.perf_counter() - t0
    return got / dt / 1e6


def publish_stream(port):
    t0 = time.perf_counter()
    s = socket.create_connection(("127.0.0.1", port))
    got = read_all(s.recv, GIB)
    s.close()
    dt = time.perf_counter() - t0
    return got / dt / 1e6


def relay_echo(cid):
    setup0 = time.perf_counter()
    p = subprocess.Popen(relay_cmd(cid, 2223), stdin=subprocess.PIPE, stdout=subprocess.PIPE, bufsize=0)
    p.stdin.write(b"hello\n"); p.stdin.flush(); p.stdout.readline()
    setup = (time.perf_counter() - setup0) * 1000
    rtts = []
    for _ in range(20):
        t0 = time.perf_counter(); p.stdin.write(b"ping\n"); p.stdin.flush(); p.stdout.readline()
        rtts.append((time.perf_counter() - t0) * 1000)
    p.stdin.close(); p.wait(timeout=10)
    return setup, statistics.median(rtts)


def publish_echo(port):
    setup0 = time.perf_counter()
    s = socket.create_connection(("127.0.0.1", port)); f = s.makefile("rwb", buffering=0)
    f.write(b"hello\n"); f.readline()
    setup = (time.perf_counter() - setup0) * 1000
    rtts = []
    for _ in range(20):
        t0 = time.perf_counter(); f.write(b"ping\n"); f.readline()
        rtts.append((time.perf_counter() - t0) * 1000)
    s.close()
    return setup, statistics.median(rtts)


def summarize(name, values, unit):
    print(f"{name}: median={statistics.median(values):.1f} {unit} min={min(values):.1f} max={max(values):.1f} (n={len(values)})")


def main():
    relay = run_container("-e", "BIND=127.0.0.1")
    publish = run_container("-e", "BIND=0.0.0.0", "-p", "127.0.0.1:0:2222", "-p", "127.0.0.1:0:2223")
    none = run_container("--network", "none", "-e", "BIND=127.0.0.1")
    try:
        ports = {}
        for cport in (2222, 2223):
            out = docker("port", publish, f"{cport}/tcp").stdout.strip().splitlines()[0]
            ports[cport] = int(out.rsplit(":", 1)[1])
        print(f"image={IMAGE} runs={RUNS}")
        summarize("relay stream MB/s", [relay_stream(relay) for _ in range(RUNS)], "MB/s")
        summarize("publish stream MB/s", [publish_stream(ports[2222]) for _ in range(RUNS)], "MB/s")
        rs = [relay_echo(relay) for _ in range(RUNS)]
        summarize("relay connection setup ms", [r[0] for r in rs], "ms")
        summarize("relay echo rtt ms", [r[1] for r in rs], "ms")
        ps = [publish_echo(ports[2223]) for _ in range(RUNS)]
        summarize("publish connection setup ms", [p[0] for p in ps], "ms")
        summarize("publish echo rtt ms", [p[1] for p in ps], "ms")
        print("--- --network none container")
        print(docker("exec", none, "ip", "-o", "addr").stdout.strip() or "(no addresses)")
        p = subprocess.run(relay_cmd(none, 2223), input=b"through-relay\n", capture_output=True, timeout=10)
        print(f"exec relay into --network none echo: {p.stdout.decode().strip()!r} rc={p.returncode}")
        egress = docker("exec", none, "sh", "-c", "timeout 3 socat -u /dev/null TCP:1.1.1.1:443 2>&1 || echo egress-blocked", check=False)
        print("egress attempt from --network none:", (egress.stdout or egress.stderr).strip())
    finally:
        for c in (relay, publish, none):
            docker("rm", "-f", c, check=False)


if __name__ == "__main__":
    sys.exit(main())
