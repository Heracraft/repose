# Run by hostd as root in a machine whose hypervisor no longer reads its
# console (DECISIONS I-2714): whoever writes to the console waits for good,
# journald first, and then every program that logs. The kernel's driver lets
# go of the port here. That hangs up on all who wait, and from then on a
# write to the console fails at once. The next boot has the console again.
set -eu
tty=$(sed 's/.* //' /sys/class/tty/console/active)
[ -n "$tty" ] || exit 0 # released before: a hostd that starts asks again
case $tty in ttyS* | ttyAMA*) ;; *) echo "console is $tty"; exit 3 ;; esac
dev=$(readlink -f "/sys/class/tty/$tty/device")
while [ ! -e "$dev/driver/unbind" ]; do
  dev=${dev%/*}
  [ "$dev" != /sys ] && [ -n "$dev" ] || { echo "no driver to unbind"; exit 3; }
done
# Closing a port waits up to 30 s for what it still holds; here that never
# leaves. TIOCGSERIAL, closing_wait = none, TIOCSSERIAL. Without perl it is
# those 30 s.
perl -e 'use Fcntl; sysopen(F, $ARGV[0], O_RDWR|O_NOCTTY|O_NONBLOCK) or exit 1; my $s = "\0" x 80;
  ioctl(F, 0x541E, $s) or exit 1; substr($s, 40, 2) = pack("S", 65535); ioctl(F, 0x541F, $s) or exit 1' "/dev/$tty" || true
echo "${dev##*/}" > "$dev/driver/unbind"
