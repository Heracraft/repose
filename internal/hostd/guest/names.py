# Runs inside the machine, as root, over guestd's Exec (names.go).
# argv: the gateway's address, "point" or "", and names-watch.sh's text.
# point: from now on ask the host's resolver, through hostd on the gateway;
#   only where that is hostd, where it finds names before the switch and
#   the machine finds them after it, and where the user set no resolver.
# Then look: can this machine look up a name? Two names under different
# operators, asked again each second for three; one answer is enough, and
# "no such name" is one: a network may filter a name and be in order.
# Prints "<resolver> <names>": host, own, absent, silent, refused or -, and
# yes or no.
import os, queue, random, socket, struct, subprocess, sys, threading

OURS = ["1.1.1.1", "8.8.8.8"]  # what the base image names (resolved.conf.d/repose.conf)
NAMES = ["github.com", "ubuntu.com"]
CONF = "/run/systemd/resolved.conf.d/repose.host.conf"  # sorts after repose.conf, gone at the next boot
REFUSED = "/run/repose/names-refused"  # the resolver process that found no names through the host
WATCH = "repose-names"
SCRIPT = "/run/repose/names-watch"  # a file: systemd would expand what looks like its own variables in an argument


def run(*argv):
    return subprocess.run(argv, capture_output=True, text=True, timeout=6)


def servers():
    for line in run("resolvectl", "dns").stdout.split("\n"):
        if line.startswith("Global:"):
            return line.split()[1:]
    return []


def resolver_pid():
    return run("systemctl", "show", "-p", "MainPID", "--value", "systemd-resolved").stdout.strip()


def ask(gateway, name, kind, cls):
    """One question to the gateway, past the machine's own resolver."""
    q = struct.pack("!6H", random.getrandbits(16), 0x100, 1, 0, 0, 0)
    q += b"".join(bytes([len(l)]) + l.encode() for l in name.split(".")) + b"\0" + struct.pack("!2H", kind, cls)
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.settimeout(1.5)
        for _ in range(2):
            try:
                s.sendto(q, (gateway, 53))
                r = s.recv(4096)
                if r[:2] == q[:2]:
                    return r
            except OSError:
                pass
    return b""


def finds(r):
    return len(r) > 12 and (r[3] & 15 == 3 or r[3] & 15 == 0 and struct.unpack("!H", r[6:8])[0] > 0)


def look():
    got = queue.Queue()

    def one(name):
        try:
            socket.getaddrinfo(name, 443, type=socket.SOCK_STREAM)
            got.put(True)
        except socket.gaierror as e:
            if e.errno == socket.EAI_NONAME:
                got.put(True)
        except OSError:
            pass

    for _ in range(3):
        for name in NAMES:
            threading.Thread(target=one, args=(name,), daemon=True).start()
        try:
            return got.get(timeout=1)
        except queue.Empty:
            pass
    return False


def watch(gateway, script):
    if run("systemctl", "is-active", WATCH).stdout.strip() != "active":
        with open(SCRIPT, "w") as f:
            f.write(script)
        run("systemd-run", "--quiet", "--collect", "--unit=" + WATCH, "--description=repose: this machine asks its host for names",
            "/bin/bash", SCRIPT, gateway, CONF, REFUSED, *NAMES)


def point(gateway, script):
    now = servers()
    if now == [gateway]:
        watch(gateway, script)
        return "host"
    if now != OURS:
        return "own"
    try:
        with open(REFUSED) as f:
            if f.read().strip() == resolver_pid():
                return "refused"  # nothing changed since it failed
    except OSError:
        pass
    if b"repose" not in ask(gateway, "hostd.repose", 16, 3)[-8:]:
        return "absent"
    if not any(finds(ask(gateway, n, 1, 1)) for n in NAMES):
        return "silent"
    os.makedirs(os.path.dirname(CONF), exist_ok=True)
    with open(CONF + ".new", "w") as f:
        f.write("# Written by repose: this machine asks its host's resolver.\n[Resolve]\nDNS=\nDNS=%s\n" % gateway)
    os.rename(CONF + ".new", CONF)
    run("systemctl", "restart", "systemd-resolved")
    if look():
        watch(gateway, script)
        return "host"
    here = any(finds(ask(gateway, n, 1, 1)) for n in NAMES)
    os.unlink(CONF)
    run("systemctl", "restart", "systemd-resolved")
    if not here:
        return "silent"  # the host lost its network meanwhile; hostd asks again
    with open(REFUSED, "w") as f:
        f.write(resolver_pid())
    return "refused"


resolver = "-"
if sys.argv[2]:
    try:
        resolver = point(sys.argv[1], sys.argv[3])
    except (OSError, subprocess.SubprocessError):
        resolver = "absent"
print(resolver, "yes" if look() else "no", flush=True)
os._exit(0)  # a lookup may still hang in its thread
