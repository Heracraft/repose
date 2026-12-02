# sample vCPU threads' schedstat every 0.25 s for 14 s; print epoch-ms, vcpu, run_ns, delay_ns
g=$1
pid=$(for d in /sys/kernel/debug/kvm/*-*/; do k=${d%/}; k=${k##*/}; p=${k%%-*}; grep -q "guest@$g" /proc/$p/cgroup 2>/dev/null && echo $p; done | head -1)
ts=$(for t in /proc/$pid/task/*; do case $(cat $t/comm) in vcpu*) echo $t;; esac; done)
end=$(( $(date +%s) + 14 ))
while [ $(date +%s) -lt $end ]; do now=$(date +%s%3N); for t in $ts; do read r d c < $t/schedstat; echo "$now $(cat $t/comm) $r $d"; done; sleep 0.25; done
