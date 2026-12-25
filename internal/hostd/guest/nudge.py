# Runs inside the machine, as root, over guestd's Exec (nudge.go).
# For each open TCP connection, in each network namespace, hand the kernel
# one stray acknowledgement that looks like it came from the far side. The
# kernel answers the real far side, and a far side that no longer knows
# the connection resets it. Prints how many connections it did.
import os, random, re, socket, struct

OPEN = ("01", "04", "05", "08")  # established, fin-wait-1, fin-wait-2, close-wait
MAPPED = "0000000000000000FFFF0000"  # ::ffff:0:0/96 as /proc/net/tcp6 prints it


def checksum(b):
    s = sum(struct.unpack("!%dH" % (len(b) // 2), b))
    while s >> 16:
        s = (s & 0xFFFF) + (s >> 16)
    return ~s & 0xFFFF


def connections(path):
    try:
        with open(path) as f:
            rows = f.read().split("\n")[1:]
    except OSError:
        return
    for row in rows:
        w = row.split()
        if len(w) < 4 or w[3] not in OPEN:
            continue
        ends = []
        for end in w[1:3]:
            host, port = end.split(":")
            if len(host) == 32:
                if not host.startswith(MAPPED):
                    break
                host = host[24:]
            ends.append((bytes.fromhex(host)[::-1], int(port, 16)))
        if len(ends) == 2 and ends[1][0][0] != 127:
            yield ends


def stray_ack(near, near_port, far, far_port, seq):
    tcp = struct.pack("!HHIIBBHHH", far_port, near_port, seq, random.getrandbits(32), 5 << 4, 0x10, 1024, 0, 0)
    c = checksum(far + near + struct.pack("!BBH", 0, socket.IPPROTO_TCP, len(tcp)) + tcp)
    tcp = tcp[:16] + struct.pack("!H", c) + tcp[18:]
    return struct.pack("!BBHHHBBH4s4s", 0x45, 0, 40, 0, 0, 64, socket.IPPROTO_TCP, 0, far, near) + tcp


done, seen = 0, set()
for pid in filter(re.compile(r"\d+$").match, os.listdir("/proc")):
    ns = "/proc/%s/ns/net" % pid
    try:
        inode = os.stat(ns).st_ino
        if inode in seen:
            continue
        fd = os.open(ns, os.O_RDONLY)
        try:
            os.setns(fd, os.CLONE_NEWNET)
        finally:
            os.close(fd)
        raw = socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_RAW)
    except OSError:
        continue  # the process ended, or its namespace is not ours to enter
    seen.add(inode)
    for path in ("/proc/thread-self/net/tcp", "/proc/thread-self/net/tcp6"):
        for (near, near_port), (far, far_port) in connections(path):
            # Two, half the sequence space apart: one at least is outside
            # the receive window, which is what the kernel answers.
            seq = random.getrandbits(32)
            try:
                for s in (seq, seq ^ (1 << 31)):
                    raw.sendto(stray_ack(near, near_port, far, far_port, s), (socket.inet_ntoa(near), 0))
                done += 1
            except OSError:
                pass
    raw.close()
print(done)
