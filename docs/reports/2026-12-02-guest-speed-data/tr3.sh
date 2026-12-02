cd ~/gs; for j in $(seq 10); do sudo ./run.sh nbT$j 6 2048 "--balloon size=0,free_page_reporting=on" "gs.rounds=0 gs.burst=1 gs.idle=60" >/dev/null 2>&1 & done
sleep 25; T=/sys/kernel/tracing/instances/gs3; sudo mkdir $T; echo 65536 | sudo tee $T/buffer_size_kb >/dev/null
for e in hyperv/hyperv_mmu_flush_tlb_multi hyperv/hyperv_nested_flush_guest_mapping hyperv/hyperv_nested_flush_guest_mapping_range hyperv/hyperv_send_ipi_mask hyperv/hyperv_send_ipi_one kvm/kvm_exit; do echo 1 | sudo tee $T/events/$e/enable >/dev/null; done
sleep 5; echo 0 | sudo tee $T/tracing_on >/dev/null
sudo cat $T/trace > /tmp/t3.txt; python3 -c "import re,collections;c=collections.Counter(re.sub(r'vcpu \\d+ ','',m.group(1)) for m in re.finditer(r' (hyperv_[a-z_]+|kvm_exit: vcpu \\d+ reason [A-Z_]+)',open('/tmp/t3.txt').read()));[print(round(v/5),'/s',k) for k,v in c.most_common(15)]"
echo 0 | sudo tee $T/events/enable >/dev/null; sudo rmdir $T; wait
