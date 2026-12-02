# global: hyperv nested EPT flush hypercalls and kvm mmu zap events for S s (private instance, removed)
S=${1:-10}; T=/sys/kernel/tracing/instances/gs2; mkdir $T || exit 1
echo 16384 > $T/buffer_size_kb; echo mono > $T/trace_clock
for e in hyperv/hyperv_nested_flush_guest_mapping hyperv/hyperv_nested_flush_guest_mapping_range kvmmmu/kvm_mmu_prepare_zap_page kvmmmu/kvm_mmu_zap_all_fast; do echo 1 > $T/events/$e/enable; done
sleep $S; echo 0 > $T/tracing_on; cat $T/trace > /tmp/gs-trace2.txt; echo 0 > $T/events/enable; rmdir $T
echo "lines $(wc -l < /tmp/gs-trace2.txt)"
grep -v '^#' /tmp/gs-trace2.txt | awk '{print $1, $5}' | sed -E 's/-[0-9]+ / /' | sort | uniq -c | sort -rn | head -20
grep -v '^#' /tmp/gs-trace2.txt | grep -m3 flush
