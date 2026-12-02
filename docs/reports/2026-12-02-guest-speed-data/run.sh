#!/bin/bash
# run.sh TAG CPUS MEM "extra ch args" "extra cmdline"  -> out-TAG.txt (serial)
cd "$(dirname "$0")"
tag=$1 cpus=$2 mem=$3 extra=$4 xcmd=$5
cp --sparse=always vol.img vol-$tag.img
CH=${CH:-./ch53}
timeout 900 ${TS:+taskset -c $TS} $CH --kernel amd64-vmlinuz --initramfs amd64-initramfs.img \
  --cmdline "console=ttyS0 panic=-1 reboot=t repose.init=/probe.sh $xcmd" \
  --cpus boot=$cpus --memory size=${mem}M,shared=on \
  --disk path=rootfs.erofs,image_type=raw,readonly=on,id=vda --disk path=vol-$tag.img,image_type=raw,direct=on,id=vdb \
  --serial file=out-$tag.txt --console off --seccomp true $extra > ch-$tag.log 2>&1
echo "exit $?" >> ch-$tag.log
rm -f vol-$tag.img
grep '^GS' out-$tag.txt
