# rprod.sh TAG NEIGHBOURS BURST: production-flag full-systemd probe guest while N bursty neighbours run
cd ~/gs; t=$1; n=$2; ld=$3
for j in $(seq $n); do sudo ./run.sh nb$t$j 6 2048 "--balloon size=0,free_page_reporting=on" "gs.rounds=0 gs.burst=$ld gs.idle=330" >/dev/null 2>&1 & done
sleep 20; echo "$t neighbours $n burst $ld idle% $(top -bn2 -d2 | grep '^%Cpu' | tail -1 | awk '{print $8}')"
sudo ./run-prod.sh $t | sed "s/^/$t /"
echo "$t idle-after% $(top -bn2 -d2 | grep '^%Cpu' | tail -1 | awk '{print $8}')"
sudo pkill -f "nb$t"; wait 2>/dev/null; echo end
