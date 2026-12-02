#!/bin/bash
# guest-speed probe as PID 1 (repose.init=/probe.sh). Output on the serial console. Rounds from cmdline gs.rounds=N.
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root
mount -t tmpfs tmpfs /tmp 2>/dev/null
R=3; L=0; I=0; for a in $(cat /proc/cmdline); do case $a in gs.rounds=*) R=${a#*=};; gs.load=*) L=${a#*=};; gs.idle=*) I=${a#*=};; esac; done
echo "GS kernel $(uname -r) nproc $(nproc) cs $(cat /sys/devices/system/clocksource/clocksource0/current_clocksource) idle $(cat /sys/devices/system/cpu/cpuidle/current_driver 2>/dev/null)"
cat > /tmp/p.py <<'PY'
import time
l=[]
for i in range(300):
  t=time.perf_counter();time.sleep(0.01);l.append((time.perf_counter()-t-0.01)*1000)
l.sort();print("GS sleep10 min %.2f p50 %.2f p99 %.2f max %.2f"%(l[0],l[150],l[296],l[-1]))
g=[];e=time.perf_counter()+3;p=time.perf_counter()
while True:
  t=time.perf_counter()
  if t-p>0.0002: g.append((t-p)*1000)
  p=t
  if t>e: break
print("GS spin3s gaps n %d lost_ms %.1f max %.2f"%(len(g),sum(g),max(g) if g else 0))
PY
tm() { local n=$1; shift; local a=(); for i in $(seq $n); do s=$(date +%s%N); "$@" >/dev/null 2>&1; a+=($(( ($(date +%s%N)-s)/1000 ))); done; printf '%s\n' "${a[@]}" | sort -n | awk -v name="$1" '{v[NR]=$1} END{printf "GS %s n %d min %.1f p50 %.1f max %.1f ms\n", name, NR, v[1]/1000, v[int((NR+1)/2)]/1000, v[NR]/1000}'; }
for i in $(seq $L); do ( while :; do :; done ) & done
grep -qw gs.hp=1 /proc/cmdline && modprobe cpuidle-haltpoll force=1 && echo "GS haltpoll $(cat /sys/devices/system/cpu/cpuidle/current_driver)"
C=0; for a in $(cat /proc/cmdline); do case $a in gs.cpuid=*) C=${a#*=};; esac; done; for i in $(seq $C); do /usr/local/bin/cpuidloop 2000 & done
S=0; M=0; for a in $(cat /proc/cmdline); do case $a in gs.sleepy=*) S=${a#*=};; gs.mem=*) M=${a#*=};; esac; done; for i in $(seq $S); do /usr/local/bin/nbload sleepy & done; for i in $(seq $M); do /usr/local/bin/nbload mem & done
B=0; for a in $(cat /proc/cmdline); do case $a in gs.burst=*) B=${a#*=};; esac; done
for i in $(seq $B); do ( while :; do for j in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do /bin/true; done; python3 -c "sum(range(200000))"; sleep 0.0$((RANDOM%9+1)); done ) & done
sleep 2
for r in $(seq $R); do
  echo "GS round $r"
  python3 /tmp/p.py
  tm 10 /bin/true
  tm 10 node -e 0
  mbd
  tm 10 bash -c 'echo {} | jq . '
done
sleep $I
echo "GS steal_ticks $(awk '/^cpu /{print $9}' /proc/stat)"
echo GS done
sync; echo o > /proc/sysrq-trigger; sleep 5
