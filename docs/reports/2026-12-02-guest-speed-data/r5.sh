# $1 tag, $2 neighbours, $3 load loops per neighbour (0 = idle)
cd ~/gs; t=$1; n=$2; ld=$3
for j in $(seq $n); do sudo ./run.sh nb$t$j 6 2048 "--balloon size=0,free_page_reporting=on" "gs.rounds=0 gs.load=0 gs.burst=$ld gs.idle=${4:-150}" >/dev/null 2>&1 & done
sleep 20; echo "$t neighbours $n load $ld hostload $(cut -d' ' -f1-3 /proc/loadavg) idle% $(top -bn2 -d2 | grep '^%Cpu' | tail -1 | awk '{print $8}')"
for i in 1 2 3; do sudo ./run.sh $t$i 6 8192 "--balloon size=0,free_page_reporting=on" "gs.rounds=1" >/dev/null; sudo grep -h -E "^GS (sleep|spin|/bin|node)|^MB (cpuid|fork\+)" out-$t$i.txt | sed "s/^/$t$i /"; done
sudo pkill -f "nb$t" ; wait 2>/dev/null; echo end
