package basedisk

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// A machine's root is a device-mapper device, repose-root-<guest>, over the
// kernel's nbd. The nbd device outlives the process that answers it: reads
// wait for the next one. The mapping is what lets a running machine leave
// both: once the image is whole, the device is pointed at the finished file.

var ne = binary.NativeEndian

// linux/nbd-netlink.h
const (
	nbdCmdConnect    = 1
	nbdCmdDisconnect = 2
	nbdCmdReconnect  = 3

	nbdAttrIndex       = 1
	nbdAttrSize        = 2
	nbdAttrBlockSize   = 3
	nbdAttrTimeout     = 4
	nbdAttrServerFlags = 5
	nbdAttrSockets     = 7
	nbdAttrDeadConn    = 8
	nbdSockItem        = 1
	nbdSockFD          = 1

	// deadConn is how long reads wait for the next process, in seconds: a
	// day, which is longer than any restart of a unit systemd restarts.
	deadConn = 86400
)

func nlAttr(t uint16, b []byte) []byte {
	o := make([]byte, 4, 4+len(b)+3)
	ne.PutUint16(o, uint16(4+len(b)))
	ne.PutUint16(o[2:], t)
	o = append(o, b...)
	for len(o)%4 != 0 {
		o = append(o, 0)
	}
	return o
}

func nl32(t uint16, v uint32) []byte { return nlAttr(t, ne.AppendUint32(nil, v)) }
func nl64(t uint16, v uint64) []byte { return nlAttr(t, ne.AppendUint64(nil, v)) }

// nlFind is the value of attribute t behind a generic netlink header.
func nlFind(d []byte, t uint16) []byte {
	if len(d) < 4 {
		return nil
	}
	for a := d[4:]; len(a) >= 4; {
		l := int(ne.Uint16(a))
		if l < 4 || l > len(a) {
			return nil
		}
		if ne.Uint16(a[2:])&^uint16(unix.NLA_F_NESTED) == t {
			return a[4:l]
		}
		a = a[min((l+3)&^3, len(a)):]
	}
	return nil
}

// genl sends one generic netlink command and returns its answer's payload.
func genl(family uint16, cmd uint8, attrs []byte) ([]byte, error) {
	s, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_GENERIC)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(s) }() // nothing is buffered
	if err := unix.Bind(s, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}
	m := make([]byte, 20, 20+len(attrs))
	ne.PutUint32(m, uint32(20+len(attrs)))
	ne.PutUint16(m[4:], family)
	ne.PutUint16(m[6:], unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	ne.PutUint32(m[8:], 1)
	m[16], m[17] = cmd, 1
	if err := unix.Sendto(s, append(m, attrs...), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}
	var data []byte
	b := make([]byte, 16<<10)
	for {
		n, _, err := unix.Recvfrom(s, b, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		msgs, err := syscall.ParseNetlinkMessage(b[:n])
		if err != nil {
			return nil, err
		}
		for _, x := range msgs {
			if x.Header.Type != unix.NLMSG_ERROR {
				data = append([]byte(nil), x.Data...)
				continue
			}
			if len(x.Data) < 4 {
				return nil, errors.New("short netlink answer")
			}
			if e := int32(ne.Uint32(x.Data)); e != 0 {
				return nil, syscall.Errno(-e)
			}
			return data, nil
		}
	}
}

func nbdFamily() (uint16, error) {
	d, err := genl(unix.GENL_ID_CTRL, unix.CTRL_CMD_GETFAMILY, nlAttr(unix.CTRL_ATTR_FAMILY_NAME, []byte("nbd\x00")))
	if err != nil {
		return 0, fmt.Errorf("the kernel's nbd: %w", err)
	}
	id := nlFind(d, unix.CTRL_ATTR_FAMILY_ID)
	if len(id) < 2 {
		return 0, errors.New("the kernel's nbd has no family")
	}
	return ne.Uint16(id), nil
}

// nbdAttach gives an nbd device a connection and returns this side of it.
// idx is the device to take over after another process, or -1 for a free one.
func nbdAttach(idx int, size int64) (*os.File, int, error) {
	fam, err := nbdFamily()
	if err != nil {
		return nil, 0, err
	}
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = unix.Close(p[0]) }() // the kernel holds its own
	socks := nlAttr(nbdAttrSockets|unix.NLA_F_NESTED, nlAttr(nbdSockItem|unix.NLA_F_NESTED, nl32(nbdSockFD, uint32(p[0]))))
	cmd, a := uint8(nbdCmdReconnect), []byte(nil)
	if idx >= 0 {
		a = nl32(nbdAttrIndex, uint32(idx))
	} else {
		cmd = nbdCmdConnect
		a = append(a, nl64(nbdAttrSize, uint64(size))...)
		a = append(a, nl64(nbdAttrBlockSize, 512)...) // sectors as a file's
		a = append(a, nl64(nbdAttrTimeout, 0)...)     // a read waits for the line
		a = append(a, nl64(nbdAttrServerFlags, nbdHasFlags|nbdReadOnly)...)
		a = append(a, nl64(nbdAttrDeadConn, deadConn)...)
	}
	d, err := genl(fam, cmd, append(a, socks...))
	if err == nil && idx < 0 {
		if v := nlFind(d, nbdAttrIndex); len(v) >= 4 {
			idx = int(ne.Uint32(v))
		} else {
			err = errors.New("the kernel named no nbd device")
		}
	}
	if err != nil {
		_ = unix.Close(p[1])
		return nil, 0, err
	}
	return os.NewFile(uintptr(p[1]), "nbd"), idx, nil
}

// nbdDetach ends an nbd device; reads that still wait on it fail.
func nbdDetach(idx int) error {
	fam, err := nbdFamily()
	if err != nil {
		return err
	}
	_, err = genl(fam, nbdCmdDisconnect, nl32(nbdAttrIndex, uint32(idx)))
	return err
}

// mapper is a machine's device-mapper device.
type mapper struct{ r shell.Runner }

func dmName(guest string) string { return "repose-root-" + guest }

func (m mapper) run(ctx context.Context, argv ...string) (string, error) {
	res, err := m.r.Run(ctx, argv...)
	return strings.TrimSpace(string(res.Stdout)), err
}

func dmTable(dev string, size int64) string { return fmt.Sprintf("0 %d linear %s 0", size/512, dev) }

// create maps guest's root to dev and returns its device number.
func (m mapper) create(ctx context.Context, guest, dev string, size int64) (major, minor uint32, err error) {
	// No read-ahead of the host's: every block it guesses is one the line
	// has to bring.
	if _, err = m.run(ctx, "dmsetup", "create", dmName(guest), "--readonly", "--readahead", "none", "--table", dmTable(dev, size)); err != nil {
		return 0, 0, err
	}
	return m.number(ctx, guest)
}

func (m mapper) number(ctx context.Context, guest string) (major, minor uint32, err error) {
	out, err := m.run(ctx, "dmsetup", "info", "-c", "--noheadings", "--separator", " ", "-o", "major,minor", dmName(guest))
	if err != nil {
		return 0, 0, err
	}
	_, err = fmt.Sscan(out, &major, &minor)
	return major, minor, err
}

// opens is how many hold guest's device open.
func (m mapper) opens(ctx context.Context, guest string) (int, error) {
	out, err := m.run(ctx, "dmsetup", "info", "-c", "--noheadings", "-o", "open", dmName(guest))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func (m mapper) remove(ctx context.Context, guest string) error {
	_, err := m.run(ctx, "dmsetup", "remove", "--retry", dmName(guest))
	return err
}

// swap points guest's running device at the finished file and leaves it to
// the kernel: the mapping and the loop device under it go by themselves when
// the last one who holds the device open closes it.
func (m mapper) swap(ctx context.Context, guest, file string, size int64) error {
	name := dmName(guest)
	loop, err := m.run(ctx, "losetup", "--find", "--show", "--read-only", "--direct-io=on", file)
	if err != nil {
		return err
	}
	// Once the mapping holds the loop device this makes it go with it; when
	// the mapping never does, it goes now.
	defer func() { _, _ = m.run(context.WithoutCancel(ctx), "losetup", "--detach", loop) }()
	if _, err := m.run(ctx, "dmsetup", "reload", name, "--readonly", "--table", dmTable(loop, size)); err != nil {
		return err
	}
	// The resume suspends the old table, waits for its reads and starts the
	// new one.
	if _, err := m.run(ctx, "dmsetup", "resume", name, "--readahead", "256"); err != nil {
		return err
	}
	_, _ = m.run(ctx, "dmsetup", "remove", "--deferred", name) // left behind until the host restarts
	return nil
}

// makeNode makes path the block device, for group gid to read.
func makeNode(path string, major, minor uint32, gid int) error {
	tmp := path + ".new"
	_ = os.Remove(tmp)
	if err := unix.Mknod(tmp, unix.S_IFBLK|0o440, int(unix.Mkdev(major, minor))); err != nil {
		return err
	}
	if err := errors.Join(os.Lchown(tmp, -1, gid), os.Chmod(tmp, 0o440)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// noReadAhead keeps the host from reading ahead on an nbd device.
func noReadAhead(idx int) {
	_ = os.WriteFile(filepath.Join("/sys/block", "nbd"+strconv.Itoa(idx), "queue/read_ahead_kb"), []byte("0"), 0o644)
}

// reserve claims the image's space, so a disk that is too small says so now
// and not in the middle of a machine's life.
func reserve(f *os.File, size int64) error {
	err := unix.Fallocate(int(f.Fd()), 0, 0, size)
	if errors.Is(err, unix.EOPNOTSUPP) {
		return f.Truncate(size)
	}
	return err
}

// dataFrom is where f has data at or after off.
func dataFrom(f *os.File, off int64) (int64, bool) {
	n, err := unix.Seek(int(f.Fd()), off, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return 0, false
	}
	if err != nil {
		return off, true
	}
	return n, true
}

func dmDev(minor uint32) string { return "/dev/dm-" + strconv.FormatUint(uint64(minor), 10) }
func nbdDev(idx int) string     { return "/dev/nbd" + strconv.Itoa(idx) }
