// hot writes the block list of a base image and its packs: what a machine
// reads to boot, and what each agent reads to start (internal/hostd/basedisk,
// DECISIONS I-2678).
//
//	hot [-arch amd64|arm64] [-keep DIR] DIR
//
// DIR holds the image's three files and gets rootfs.blocks and hot-*.zst. The
// image is booted once under QEMU with a disk that notes what is read. It runs
// under emulation where there is no KVM, which a CI runner need not have: a
// start is slow then, and reads the same.
//
// Needs: qemu-system-x86_64 or qemu-system-aarch64, and mkfs.ext4.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/heracraft/repose/internal/hostd/basedisk"
)

//go:embed hot.sh
var script []byte

// ip is the address of QEMU's own network, as hostd gives a machine its.
const ip = "ip=10.0.2.15::10.0.2.2:255.255.255.0:hot:eth0:off"

// limit is how long the whole machine may take.
const limit = 25 * time.Minute

func main() {
	arch := flag.String("arch", runtime.GOARCH, "the image's architecture")
	keep := flag.String("keep", "", "leave the console and the lists of blocks in this directory")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hot [-arch amd64|arm64] [-keep DIR] DIR")
		os.Exit(2)
	}
	if err := run(flag.Arg(0), *arch, *keep); err != nil {
		fmt.Fprintln(os.Stderr, "hot:", err)
		os.Exit(1)
	}
}

func run(dir, arch, keep string) error {
	root := filepath.Join(dir, "rootfs.erofs")
	lists, console, err := record(dir, root, arch)
	if keep != "" {
		_ = os.WriteFile(filepath.Join(keep, "console"), console, 0o644)
		for _, l := range lists {
			var b bytes.Buffer
			for _, i := range l.Blocks {
				_, _ = fmt.Fprintln(&b, i)
			}
			_ = os.WriteFile(filepath.Join(keep, l.Name+".blocks"), b.Bytes(), 0o644)
		}
	}
	if err != nil {
		_, _ = os.Stderr.Write(console[max(0, len(console)-4000):])
		return err
	}
	ix, err := basedisk.Publish(root, dir, lists)
	if err != nil {
		return err
	}
	for _, p := range ix.Packs {
		fmt.Printf("%s: %d blocks, %d MB, %d MB packed\n", p.Name, len(p.Blocks), len(p.Blocks)*basedisk.Block/1e6, p.Size/1e6)
	}
	return nil
}

var said = regexp.MustCompile(`HOT ([a-z]+)\r?\n`)

func record(dir, root, arch string) (lists []basedisk.List, console []byte, err error) {
	tmp, err := os.MkdirTemp("", "hot")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // scratch
	vol := filepath.Join(tmp, "volume")
	if err := volume(tmp, vol); err != nil {
		return nil, nil, err
	}
	sock := filepath.Join(tmp, "disk")
	l, err := net.Listen("unix", sock)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = l.Close() }() // the machine is gone
	rec, err := basedisk.NewRecorder(root, l)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "qemu-system-x86_64", "-machine", "q35", "-append", "console=ttyS0 "+ip)
	if arch == "arm64" {
		cmd = exec.CommandContext(ctx, "qemu-system-aarch64", "-machine", "virt", "-append", "console=ttyAMA0 "+ip)
	}
	accel, cpu := "tcg,thread=multi", "max"
	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err == nil && arch == runtime.GOARCH {
		_ = f.Close() // only asked whether it may be used
		accel, cpu = "kvm", "host"
	} else if arch == "arm64" {
		cpu = "max,pauth-impdef=on" // the real one costs a third of the time
	}
	cmd.Args = append(cmd.Args, "-accel", accel, "-cpu", cpu, "-smp", fmt.Sprint(min(4, runtime.NumCPU())), "-m", "4096",
		"-nographic", "-monitor", "none", "-serial", "stdio", "-no-reboot",
		"-kernel", filepath.Join(dir, "vmlinuz"), "-initrd", filepath.Join(dir, "initramfs.img"),
		"-drive", "file=nbd+unix:///?socket="+sock+",format=raw,readonly=on,if=none,id=root", "-device", "virtio-blk-pci,drive=root",
		"-drive", "file="+vol+",format=raw,if=none,id=vol", "-device", "virtio-blk-pci,drive=vol",
		// A link as a machine has one, and nobody at the other end: an agent
		// without any shows no first screen.
		"-nic", "user,restrict=on,model=virtio-net-pci")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	fmt.Printf("booting the image (%s, %s)\n", arch, accel)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	seen, ended := 0, false
	buf := make([]byte, 64<<10)
	for {
		n, rerr := out.Read(buf)
		console = append(console, buf[:n]...)
		for {
			m := said.FindSubmatchIndex(console[seen:])
			if m == nil {
				break
			}
			name := string(console[seen+m[2] : seen+m[3]])
			seen += m[1]
			if name == "end" {
				ended = true
				continue
			}
			got := rec.Take()
			fmt.Printf("%s: %d blocks after %d s\n", name, len(got), int(time.Since(start).Seconds()))
			lists = append(lists, basedisk.List{Name: name, Blocks: got, Background: name == "tools"})
		}
		if rerr != nil {
			break
		}
	}
	werr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return lists, console, fmt.Errorf("the machine did not finish in %s", limit)
	case !ended:
		return lists, console, errors.Join(errors.New("the machine ended before it had read everything"), werr, errors.New(stderr.String()))
	case len(lists) < 2 || lists[0].Name != basedisk.Boot || len(lists[1].Blocks) < 100:
		return lists, console, errors.New("the machine read next to nothing: the agents did not start")
	}
	return lists, console, nil
}

// volume makes the machine's own disk: empty but for the unit that runs
// hot.sh, in the upper layer of the root the initramfs composes.
func volume(tmp, vol string) error {
	seed := filepath.Join(tmp, "seed")
	sys := filepath.Join(seed, "overlay/upper/etc/systemd/system")
	if err := os.MkdirAll(filepath.Join(sys, "multi-user.target.wants"), 0o755); err != nil {
		return err
	}
	unit := `[Unit]
DefaultDependencies=no
After=multi-user.target
[Service]
ExecStart=/bin/bash /etc/systemd/system/repose-hot.sh
`
	err := errors.Join(
		os.WriteFile(filepath.Join(sys, "repose-hot.sh"), script, 0o755),
		os.WriteFile(filepath.Join(sys, "repose-hot.service"), []byte(unit), 0o644),
		os.Symlink("../repose-hot.service", filepath.Join(sys, "multi-user.target.wants/repose-hot.service")))
	if err != nil {
		return err
	}
	f, err := os.Create(vol)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(8<<30), f.Close()); err != nil {
		return err
	}
	cmd := exec.Command("mkfs.ext4", "-q", "-L", "repose-rw", "-E", "root_owner=0:0", "-d", seed, vol)
	cmd.Stderr, cmd.Stdout = os.Stderr, io.Discard
	return cmd.Run()
}
