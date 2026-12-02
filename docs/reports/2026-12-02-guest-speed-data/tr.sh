# trace one vCPU thread in a private tracefs instance for $3 s; read-only observation, instance removed after
g=$1; v=$2; S=${3:-8}; T=/sys/kernel/tracing/instances/gs
pid=$(for d in /sys/kernel/debug/kvm/*-*/; do k=${d%/}; k=${k##*/}; p=${k%%-*}; grep -q "guest@$g" /proc/$p/cgroup 2>/dev/null && echo $p; done | head -1)
tid=$(for t in /proc/$pid/task/*; do [ "$(cat $t/comm)" = vcpu$v ] && echo ${t##*/}; done)
mkdir $T || exit 1
echo 32768 > $T/buffer_size_kb
echo mono > $T/trace_clock
echo "common_pid == $tid" > $T/events/kvm/kvm_entry/filter
echo "common_pid == $tid" > $T/events/kvm/kvm_exit/filter
echo "prev_pid == $tid || next_pid == $tid" > $T/events/sched/sched_switch/filter
echo "pid == $tid" > $T/events/sched/sched_migrate_task/filter; echo 1 > $T/events/sched/sched_migrate_task/enable; echo 1 > $T/events/kvm/kvm_entry/enable; echo 1 > $T/events/kvm/kvm_exit/enable; echo 1 > $T/events/sched/sched_switch/enable
echo "T0 $(date +%s%N)"
sleep $S
echo 0 > $T/tracing_on
cat $T/trace > /tmp/gs-trace.txt
echo 0 > $T/events/enable; rmdir $T
echo "tid $tid lines $(wc -l < /tmp/gs-trace.txt)"
