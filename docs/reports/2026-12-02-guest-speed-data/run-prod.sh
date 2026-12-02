#!/bin/bash
# run-prod.sh TAG [CPUS MEM]: the published base with production's CH 53 argv (hostd, 2026-12-02), full systemd boot,
# the probe as a systemd unit (3 runs, 30 s apart, after 60 s). Serial goes to a file instead of a socket.
cd "$(dirname "$0")"; t=$1; cpus=${2:-6}; mem=${3:-8192}
d=/run/gs-$t; mkdir -p $d/auth; cp --sparse=always vol2.img vol-$t.img
tap=tap-$t; ip tuntap add $tap mode tap 2>/dev/null; ip link set $tap up
/usr/libexec/virtiofsd --socket-path=$d/virtiofsd.sock --shared-dir=$d/auth --sandbox none >/dev/null 2>&1 &
sleep 1
timeout 1200 ./ch53 --api-socket $d/ch.sock --kernel amd64-vmlinuz --initramfs amd64-initramfs.img \
 --cmdline "console=ttyS0 ip=10.64.4.33::10.64.4.1:255.255.252.0:$t:eth0:off systemd.hostname=$t panic=-1 reboot=t gs.rounds=1" \
 --cpus boot=$cpus --memory size=${mem}M,shared=on \
 --disk path=rootfs.erofs,image_type=raw,readonly=on,id=vda \
 --disk path=vol-$t.img,image_type=raw,direct=on,id=vdb,bw_size=120000000,bw_refill_time=1000,ops_size=3000,ops_refill_time=1000 \
 --net tap=$tap,mac=52:54:fc:9b:47:fe --vsock cid=1031,socket=$d/vsock.sock --serial file=out-$t.txt --console off --seccomp true \
 --fs tag=claude-auth,socket=$d/virtiofsd.sock --balloon size=0,free_page_reporting=on > ch-$t.log 2>&1
echo "exit $?" >> ch-$t.log; kill %1 2>/dev/null; ip link del $tap; rm -rf $d vol-$t.img
grep -a -E "^GS (sleep|spin|/bin|node)|^MB (cpuid|fork)" out-$t.txt
