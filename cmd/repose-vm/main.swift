// repose-vm: one Virtualization.framework VM a process, for hostd on macOS
// (design 2, DECISIONS I-1664).
//
// It takes the Cloud Hypervisor argv hostd already renders (ch.Spec.Args,
// ch.RestoreArgs) and answers the parts of Cloud Hypervisor hostd talks to,
// so hostd's ch.HTTP client, vsockclient.CHDialer and console tailer work
// unchanged:
//
//   --api-socket PATH   CH's HTTP API subset: PUT vm.shutdown, vmm.shutdown,
//                       vm.pause, vm.resume, vm.snapshot; GET vm.info,
//                       vmm.ping; vm.resize-disk is refused (VZ cannot
//                       resize an attached disk; the guest grows at its next
//                       start, I-1660).
//   --vsock cid=N,socket=PATH   CH's hybrid vsock: a client connects, sends
//                       "CONNECT <port>\n", gets "OK <port>\n" and a stream
//                       to that guest port.
//   --serial socket=PATH  the guest's console (hvc0) on a unix socket.
//   --kernel --initramfs --cmdline --cpus boot=N --memory size=NM
//   --disk path=P[,readonly=on]... (in order: vda, vdb). A read-only disk
//                       whose path is a socket is a network block device
//                       (NBD): the root of a machine whose image is still
//                       arriving (internal/hostd/basedisk, DECISIONS I-2678).
//   --net tap=T,mac=M   a file-handle NIC: unixgram to NETDIR/T.sock, the
//                       first datagram "VFKT" (vfkit's protocol), then one
//                       Ethernet frame a datagram. Without --net-dir it is
//                       VZ's NAT (lab only).
//   --balloon ...       VZ's traditional balloon (no free page reporting).
//   --restore source_url=file://DIR  restore DIR/vz.state with the config
//                       saved beside it (DIR/repose-vm.json); the VM comes up
//                       paused, as CH's does, and the API socket appears once
//                       it is restored.
//   --console off, --seccomp, --fs: accepted, ignored (no virtiofsd here).
//
// Its own flags, which hostd's launchd substrate appends:
//   --net-dir DIR --net-mtu N   the switch's sockets and the NIC's MTU
//   --park-dir DIR      on SIGTERM a running VM is paused and saved to DIR
//                       before the process exits (a launcher upgrade, a
//                       park repose starts); without it SIGTERM presses the
//                       guest's power button, and cuts its power 20 s later.
//
// The save file is encrypted by VZ with a Secure Enclave key of the logged-in
// user: it must run as that user, in that user's session, and a restore
// needs the session unlocked (DECISIONS I-1662). It is signed ad hoc with
// com.apple.security.virtualization (build.sh).
import Darwin
import Foundation
import Virtualization

setvbuf(stdout, nil, _IOLBF, 0)
setvbuf(stderr, nil, _IOLBF, 0)

func now() -> Double { Date().timeIntervalSince1970 }
// say writes one event line. Ids, states and durations only; never what a
// guest printed (that goes to the console socket).
func say(_ s: String) { FileHandle.standardError.write((String(format: "%.3f repose-vm ", now()) + s + "\n").data(using: .utf8)!) }
func die(_ s: String, _ code: Int32 = 2) -> Never { say("fatal " + s); exit(code) }

// ---------------------------------------------------------------- argv ---

struct Disk: Codable { var path: String; var readOnly: Bool }

struct Spec: Codable {
  var apiSocket = ""
  var kernel = ""
  var initramfs = ""
  var cmdline = ""
  var cpus = 1
  var memMiB: UInt64 = 1024
  var disks: [Disk] = []
  var tap = ""
  var mac = ""
  var vsockSocket = ""
  var serialSocket = ""
  var balloon = false
  var netDir = ""
  var netMTU = 1500
  var parkDir = ""
  // The writable volume's VZ caching and synchronization modes
  // (--disk-cache automatic|cached|uncached, --disk-sync full|fsync|none);
  // the read-only root keeps the defaults.
  var diskCache = "automatic"
  var diskSync = "full"
  var shares: [Share] = []
  // Opt-in Apple Silicon Vulkan 1.4 GPU passthrough (DECISIONS I-2808).
  // Off by default; proportional SHM BAR (4 GiB on <=16 GB RAM, 8 GiB on 24 GB+).
  var gpu = false
  var gpuShmMiB: UInt64 = 0
  var gpuLibDir = ""
}

func defaultGPUShmMiB() -> UInt64 {
  let hostRAM = ProcessInfo.processInfo.physicalMemory
  let sixteenGiB: UInt64 = 16 * 1024 * 1024 * 1024
  return hostRAM <= sixteenGiB ? 4096 : 8192
}

// A shared directory: hostd names it in a share-dir file beside the
// virtio-fs socket path Cloud Hypervisor's --fs carries (the login share,
// DECISIONS I-1666); VZ attaches the directory itself under the tag.
struct Share: Codable { var tag: String; var dir: String }

// opts parses CH's "k=v,k=v" option lists.
func opts(_ s: String) -> [String: String] {
  var m: [String: String] = [:]
  for kv in s.split(separator: ",") {
    let p = kv.split(separator: "=", maxSplits: 1).map(String.init)
    m[p[0]] = p.count > 1 ? p[1] : ""
  }
  return m
}

// mib parses CH's sizes: 4096M, 4G, 1048576K, plain bytes.
func mib(_ s: String) -> UInt64 {
  let u = s.uppercased()
  if u.hasSuffix("G") { return UInt64(u.dropLast())! * 1024 }
  if u.hasSuffix("M") { return UInt64(u.dropLast())! }
  if u.hasSuffix("K") { return UInt64(u.dropLast())! / 1024 }
  return UInt64(u)! / (1024 * 1024)
}

// fileURLPath reads a source_url=file:///dir.
func fileURLPath(_ s: String) -> String {
  guard let u = URL(string: s), u.isFileURL else { die("restore source_url \(s) is not a file URL") }
  return u.path
}

var spec = Spec()
var restoreDir: String? = nil
var bootArgs = Array(CommandLine.arguments.dropFirst())

func parse(_ a: [String], into s: inout Spec, restore: inout String?) {
  var i = 0
  func next() -> String {
    i += 1
    guard i < a.count else { die("\(a[i - 1]) needs a value") }
    return a[i]
  }
  while i < a.count {
    let f = a[i]
    switch f {
    case "--api-socket": s.apiSocket = next()
    case "--kernel": s.kernel = next()
    case "--initramfs": s.initramfs = next()
    case "--cmdline": s.cmdline = next()
    case "--cpus": s.cpus = Int(opts(next())["boot"] ?? "1") ?? 1
    case "--memory": s.memMiB = mib(opts(next())["size"] ?? "1024M")
    case "--disk":
      let o = opts(next())
      guard let p = o["path"] else { die("--disk without path") }
      s.disks.append(Disk(path: p, readOnly: o["readonly"] == "on"))
    case "--net":
      let o = opts(next()); s.tap = o["tap"] ?? ""; s.mac = o["mac"] ?? ""
    case "--vsock": s.vsockSocket = opts(next())["socket"] ?? ""
    case "--serial": s.serialSocket = opts(next())["socket"] ?? ""
    case "--balloon": _ = next(); s.balloon = true
    case "--restore": restore = fileURLPath(opts(next())["source_url"] ?? "")
    case "--fs":
      let o = opts(next())
      if let tag = o["tag"], let sock = o["socket"] {
        let f = (sock as NSString).deletingLastPathComponent + "/share-dir"
        if let d = try? String(contentsOfFile: f, encoding: .utf8) {
          s.shares.append(Share(tag: tag, dir: d.trimmingCharacters(in: .whitespacesAndNewlines)))
        }
      }
    case "--console", "--seccomp": _ = next()
    case "--net-dir": s.netDir = next()
    case "--net-mtu": s.netMTU = Int(next()) ?? 1500
    case "--park-dir": s.parkDir = next()
    case "--disk-cache": s.diskCache = next()
    case "--disk-sync": s.diskSync = next()
    case "--gpu": s.gpu = true
    case "--gpu-shm-mib": s.gpuShmMiB = UInt64(next()) ?? 0
    case "--gpu-lib-dir": s.gpuLibDir = next()
    case "cloud-hypervisor": break  // argv[0] as hostd renders it, when passed through
    default: die("unknown argument \(f)")
    }
    i += 1
  }
}

parse(bootArgs, into: &spec, restore: &restoreDir)

// A restore takes the boot's config from the snapshot (as CH's config.json
// does): the disks, kernel, NIC and sockets are the guest's of today, all
// derived from its id. The substrate's own flags of this start win.
struct Saved: Codable { var args: [String]; var machineID: Data }
var savedMachineID: Data? = nil
if let dir = restoreDir {
  guard let d = FileManager.default.contents(atPath: dir + "/repose-vm.json"),
        let sv = try? JSONDecoder().decode(Saved.self, from: d) else { die("no repose-vm.json in the restore directory", 3) }
  let api = spec.apiSocket, keep = spec
  var s2 = Spec(), r2: String? = nil
  parse(sv.args, into: &s2, restore: &r2)
  s2.apiSocket = api.isEmpty ? s2.apiSocket : api
  if !keep.netDir.isEmpty { s2.netDir = keep.netDir }
  if keep.netMTU != 1500 { s2.netMTU = keep.netMTU }
  s2.parkDir = keep.parkDir
  s2.diskCache = keep.diskCache
  s2.diskSync = keep.diskSync
  if !keep.gpuLibDir.isEmpty { s2.gpuLibDir = keep.gpuLibDir }
  spec = s2
  bootArgs = sv.args
  savedMachineID = sv.machineID
}
// The boot argv without the substrate's flags, which a later save stores.
func coreArgs(_ a: [String]) -> [String] {
  var out: [String] = []; var i = 0
  while i < a.count {
    if ["--net-dir", "--net-mtu", "--park-dir", "--disk-cache", "--disk-sync", "--gpu-lib-dir"].contains(a[i]) { i += 2; continue }
    out.append(a[i]); i += 1
  }
  return out
}
bootArgs = coreArgs(bootArgs)

guard !spec.apiSocket.isEmpty else { die("--api-socket is required") }
let guestDir = (spec.apiSocket as NSString).deletingLastPathComponent

// The kernel line hostd renders names the serial console CH gives aarch64
// (ttyAMA0, a PL011); VZ's is a virtio console, hvc0.
func vzCmdline(_ c: String) -> String {
  c.split(separator: " ").map { w -> String in
    w.hasPrefix("console=") ? "console=hvc0" : String(w)
  }.joined(separator: " ")
}

// ---------------------------------------------------------------- sockets ---

func sockaddrUn(_ p: String) -> sockaddr_un {
  var sa = sockaddr_un()
  sa.sun_family = sa_family_t(AF_UNIX)
  let u = Array(p.utf8)
  // macOS's sun_path is 104 bytes with its NUL.
  if u.count >= MemoryLayout.size(ofValue: sa.sun_path) { die("unix socket path of \(u.count) bytes is too long (under 104): \(p)") }
  withUnsafeMutableBytes(of: &sa.sun_path) { b in for i in 0..<u.count { b[i] = u[i] } }
  return sa
}

func listenUnix(_ path: String) -> Int32 {
  unlink(path)
  let fd = socket(AF_UNIX, SOCK_STREAM, 0)
  precondition(fd >= 0)
  var sa = sockaddrUn(path)
  let len = socklen_t(MemoryLayout<sockaddr_un>.size)
  let rc = withUnsafePointer(to: &sa) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, len) } }
  if rc != 0 { die("bind \(path): errno \(errno)") }
  chmod(path, 0o600)
  if listen(fd, 128) != 0 { die("listen \(path): errno \(errno)") }
  return fd
}

func writeAll(_ fd: Int32, _ d: Data) -> Bool {
  var ok = true
  d.withUnsafeBytes { (b: UnsafeRawBufferPointer) in
    var off = 0
    while off < b.count {
      let n = Darwin.write(fd, b.baseAddress! + off, b.count - off)
      if n < 0 { if errno == EINTR { continue }; ok = false; return }
      off += n
    }
  }
  return ok
}

// acceptLoop runs handle for each connection on its own thread.
func acceptLoop(_ lfd: Int32, _ name: String, _ handle: @escaping (Int32) -> Void) {
  Thread.detachNewThread {
    while true {
      let c = accept(lfd, nil, nil)
      if c < 0 { if errno == EINTR || errno == ECONNABORTED { continue }; say("accept \(name) errno \(errno)"); return }
      var one: Int32 = 1
      setsockopt(c, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(4))
      Thread.detachNewThread { handle(c) }
    }
  }
}

// pump copies from one fd to another until EOF, then half-closes.
func pump(_ from: Int32, _ to: Int32, onEnd: @escaping () -> Void) {
  Thread.detachNewThread {
    var buf = [UInt8](repeating: 0, count: 256 * 1024)
    while true {
      let n = buf.withUnsafeMutableBytes { read(from, $0.baseAddress!, $0.count) }
      if n < 0 && errno == EINTR { continue }
      if n <= 0 { break }
      if !writeAll(to, Data(buf[0..<n])) { break }
    }
    shutdown(to, SHUT_WR)
    onEnd()
  }
}

// ---------------------------------------------------------------- config ---

func machineIDPath() -> String { guestDir + "/vz.machine-id" }

func platform() -> VZGenericPlatformConfiguration {
  let p = VZGenericPlatformConfiguration()
  // A restore needs the identifier the VM was saved with (tart 3207aa6).
  if let d = savedMachineID ?? FileManager.default.contents(atPath: machineIDPath()),
     let id = VZGenericMachineIdentifier(dataRepresentation: d) {
    p.machineIdentifier = id
  }
  FileManager.default.createFile(atPath: machineIDPath(), contents: p.machineIdentifier.dataRepresentation,
                                 attributes: [.posixPermissions: 0o600])
  return p
}

// The NIC's datagram socket and the switch port it is connected to. A new
// hostd binds a new port socket, and VZ drops a file-handle attachment
// whose peer went away (the guest's eth0 lost carrier for good, lab Mac
// 16:02Z): so a reconnect makes a new socket and gives the running VM a
// new attachment, when told (vm.net-reconnect) or when the launcher sees
// the port's socket file change.
var netRemote = ""
var netLocal = ""
var netInode: ino_t = 0
let netLock = NSLock()
var netFd: Int32 = -1

func inode(_ p: String) -> ino_t {
  var st = stat()
  return stat(p, &st) == 0 ? st.st_ino : 0
}

// netSocket makes the datagram socket bound to netLocal and connected to
// netRemote, and sends vfkit's "VFKT"; -1 when the port refuses.
func netSocket() -> Int32 {
  let fd = socket(AF_UNIX, SOCK_DGRAM, 0)
  precondition(fd >= 0)
  unlink(netLocal)
  var l = sockaddrUn(netLocal), r = sockaddrUn(netRemote)
  let len = socklen_t(MemoryLayout<sockaddr_un>.size)
  if withUnsafePointer(to: &l, { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, len) } }) != 0 { die("bind \(netLocal): errno \(errno)") }
  var snd: Int32 = 1 << 20, rcv: Int32 = 4 << 20
  setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &snd, socklen_t(4))
  setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &rcv, socklen_t(4))
  if withUnsafePointer(to: &r, { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, len) } }) != 0 {
    say("event=net_connect_error errno=\(errno)")
    close(fd)
    return -1
  }
  _ = "VFKT".withCString { send(fd, $0, 4, 0) }
  return fd
}

func attachment(_ fd: Int32) -> VZFileHandleNetworkDeviceAttachment {
  let at = VZFileHandleNetworkDeviceAttachment(fileHandle: FileHandle(fileDescriptor: fd, closeOnDealloc: true))
  at.maximumTransmissionUnit = spec.netMTU
  return at
}

// netConnect replaces the running VM's NIC attachment with a new socket.
func netConnect() -> Bool {
  netLock.lock(); defer { netLock.unlock() }
  let fd = netSocket()
  if fd < 0 { return false }
  netInode = inode(netRemote)
  netFd = fd
  let at = attachment(fd)
  DispatchQueue.main.async { vm.networkDevices.first?.attachment = at }
  return true
}

func unixgram(_ remote: String, local: String) -> Int32 {
  netRemote = remote; netLocal = local
  let fd = netSocket()
  if fd < 0 { die("connect \(remote): the switch port is not there", 4) }
  netFd = fd
  netInode = inode(remote)
  // Watch the port: a hostd that restarted binds a new socket file.
  Thread.detachNewThread {
    while true {
      sleep(1)
      let i = inode(netRemote)
      netLock.lock(); let changed = i != 0 && i != netInode; netLock.unlock()
      if changed && netConnect() { say("event=net_reconnected by=watch") }
    }
  }
  return fd
}

// The console: VZ writes the guest's hvc0 to a pipe this process drains
// always (a full pipe would stall the guest) and copies to whoever is
// connected to the serial socket; what they type goes to the guest.
let consoleOut = Pipe(), consoleIn = Pipe()
let consoleLock = NSLock()
var consoleClients: [Int32] = []

// Optional VirtIO-GPU controller attached only when --gpu is passed on
// macOS 27+ (DECISIONS I-2808). Stored as AnyObject so main.swift compiles
// cleanly against macOS 14/15 SDKs as well as macOS 27+.
var gpuControllerObj: AnyObject? = nil

// socketAt is the socket path names, itself or by a link; nil for a file.
func socketAt(_ path: String) -> String? {
  var st = stat()
  guard stat(path, &st) == 0, st.st_mode & S_IFMT == S_IFSOCK else { return nil }
  return URL(fileURLWithPath: path).resolvingSymlinksInPath().path
}

// The framework connects again by itself when the server comes back; this
// only says so in the machine's log.
final class RootDelegate: NSObject, VZNetworkBlockDeviceStorageDeviceAttachmentDelegate {
  func attachmentWasConnected(_ a: VZNetworkBlockDeviceStorageDeviceAttachment) { say("event=root_connected") }
  func attachment(_ a: VZNetworkBlockDeviceStorageDeviceAttachment, didEncounterError e: Error) {
    say("event=root_error err=\((e as NSError).code)")
  }
}
let rootDelegate = RootDelegate()
var rootIsNBD = false

func openDiskAttachment(_ d: Disk, cache: VZDiskImageCachingMode, sync: VZDiskImageSynchronizationMode) throws -> VZDiskImageStorageDeviceAttachment {
  // Immediate --restore after a prior VM process exited can briefly race
  // Virtualization.framework's APFS storage file lock release (~0.5 s settle).
  let maxAttempts = (restoreDir != nil && !d.readOnly) ? 5 : 1
  var lastErr: Error? = nil
  for attempt in 1...maxAttempts {
    do {
      return try VZDiskImageStorageDeviceAttachment(url: URL(fileURLWithPath: d.path), readOnly: d.readOnly,
                                                    cachingMode: cache, synchronizationMode: sync)
    } catch {
      lastErr = error
      if attempt < maxAttempts {
        usleep(250_000)
      }
    }
  }
  throw lastErr!
}
func configuration() -> VZVirtualMachineConfiguration {
  let c = VZVirtualMachineConfiguration()
  let bl = VZLinuxBootLoader(kernelURL: URL(fileURLWithPath: spec.kernel))
  if !spec.initramfs.isEmpty { bl.initialRamdiskURL = URL(fileURLWithPath: spec.initramfs) }
  bl.commandLine = vzCmdline(spec.cmdline)
  c.bootLoader = bl
  c.cpuCount = max(VZVirtualMachineConfiguration.minimumAllowedCPUCount, min(spec.cpus, VZVirtualMachineConfiguration.maximumAllowedCPUCount))
  c.memorySize = spec.memMiB * 1024 * 1024
  c.platform = platform()
  do {
    c.storageDevices = try spec.disks.map { d in
      if d.readOnly, let sock = socketAt(d.path) {
        var u = URLComponents()
        u.scheme = "nbd+unix"; u.host = ""; u.path = "/"
        u.queryItems = [URLQueryItem(name: "socket", value: sock)]
        let a = try VZNetworkBlockDeviceStorageDeviceAttachment(url: u.url!, timeout: 30, isForcedReadOnly: true, synchronizationMode: .none)
        a.delegate = rootDelegate
        rootIsNBD = true
        return VZVirtioBlockDeviceConfiguration(attachment: a)
      }
      let cache: VZDiskImageCachingMode = d.readOnly ? .automatic : ["cached": .cached, "uncached": .uncached][spec.diskCache] ?? .automatic
      let sync: VZDiskImageSynchronizationMode = d.readOnly ? .full : ["fsync": .fsync, "none": .none][spec.diskSync] ?? .full
      let a = try openDiskAttachment(d, cache: cache, sync: sync)
      return VZVirtioBlockDeviceConfiguration(attachment: a)
    }
  } catch { die("disk: \(error)") }
  let n = VZVirtioNetworkDeviceConfiguration()
  if spec.netDir.isEmpty {
    n.attachment = VZNATNetworkDeviceAttachment()
  } else {
    n.attachment = attachment(unixgram(spec.netDir + "/" + spec.tap + ".sock", local: guestDir + "/net0.dgram"))
  }
  if !spec.mac.isEmpty, let m = VZMACAddress(string: spec.mac) { n.macAddress = m }
  c.networkDevices = [n]
  c.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
  if spec.balloon { c.memoryBalloonDevices = [VZVirtioTraditionalMemoryBalloonDeviceConfiguration()] }
  c.socketDevices = [VZVirtioSocketDeviceConfiguration()]
  let con = VZVirtioConsoleDeviceSerialPortConfiguration()
  con.attachment = VZFileHandleSerialPortAttachment(fileHandleForReading: consoleIn.fileHandleForReading,
                                                    fileHandleForWriting: consoleOut.fileHandleForWriting)
  c.serialPorts = [con]
  for sh in spec.shares {
    let fs = VZVirtioFileSystemDeviceConfiguration(tag: sh.tag)
    fs.share = VZSingleDirectoryShare(directory: VZSharedDirectory(url: URL(fileURLWithPath: sh.dir), readOnly: false))
    c.directorySharingDevices.append(fs)
  }
  if spec.gpu {
    #if HAS_VZ_CUSTOM_VIRTIO_DEVICE
    if #available(macOS 27.0, *) {
      let shmMiB = spec.gpuShmMiB > 0 ? spec.gpuShmMiB : defaultGPUShmMiB()
      let ctrl = ReposeVirtioGPUController(shmSizeMiB: shmMiB, gpuLibDir: spec.gpuLibDir)
      gpuControllerObj = ctrl
      c.customVirtioDevices.append(ctrl.makeConfiguration())
    } else {
      die("--gpu requires macOS 27 or later")
    }
    #else
    die("--gpu requires a repose-vm binary built with the macOS 27 SDK")
    #endif
  }
  do { try c.validate() } catch { die("config: \(error)") }
  return c
}

let vmConfig = configuration()
let vm = VZVirtualMachine(configuration: vmConfig)

final class Delegate: NSObject, VZVirtualMachineDelegate {
  func guestDidStop(_ vm: VZVirtualMachine) { say("event=guest_stopped"); exit(0) }
  func virtualMachine(_ vm: VZVirtualMachine, didStopWithError e: Error) { say("event=vm_error err=\((e as NSError).code)"); exit(1) }
  func virtualMachine(_ vm: VZVirtualMachine, networkDevice: VZNetworkDevice, attachmentWasDisconnectedWithError e: Error) {
    say("event=nic_disconnected err=\((e as NSError).code)")
    // A port that comes back gets a new attachment from the watch; try
    // once now too, a second on.
    DispatchQueue.global().asyncAfter(deadline: .now() + 1) { if netConnect() { say("event=net_reconnected by=disconnect") } }
  }
}
let delegate = Delegate()
vm.delegate = delegate

func stateName() -> String {
  switch vm.state {
  case .running: return "Running"
  case .paused: return "Paused"
  case .stopped: return "Shutdown"
  case .starting, .resuming, .restoring: return "Created"
  case .pausing, .saving: return "Running"
  case .stopping: return "Shutdown"
  case .error: return "Shutdown"
  @unknown default: return ""
  }
}

// onMain runs f on the VM's queue (main) and waits for its completion.
func onMain<T>(_ f: @escaping (@escaping (T) -> Void) -> Void) -> T {
  let sem = DispatchSemaphore(value: 0)
  var out: T? = nil
  DispatchQueue.main.async { f { v in out = v; sem.signal() } }
  sem.wait()
  return out!
}

// pressPower presses the guest's power button (the virtual machine's
// gpio-keys on arm64). On the main queue only.
func pressPower() -> String? {
  guard vm.canRequestStop else { return "the VM is \(stateName())" }
  do { try vm.requestStop() } catch { return error.localizedDescription }
  return nil
}

// save writes the paused VM to dir: VZ's state file and the argv and
// machine identifier a restore needs.
func save(_ dir: String, _ done: @escaping (String?) -> Void) {
  if rootIsNBD {
    say("event=save_refused reason=nbd_root")
    done("nbd_root: cannot save a VM while its root is a network block device; stop and start it once the image is whole")
    return
  }
  #if HAS_VZ_CUSTOM_VIRTIO_DEVICE
  if #available(macOS 27.0, *), let ctrl = gpuControllerObj as? ReposeVirtioGPUController,
     ctrl.hasActiveGPUMappings() {
    say("event=save_refused reason=gpu_active")
    done("gpu_active: an active GPU process holds mapped VRAM; stop it before freezing")
    return
  }
  #endif
  do { try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700]) }
  catch { done("mkdir: \(error)"); return }
  let t = now()
  let id = (vmConfig.platform as? VZGenericPlatformConfiguration)?.machineIdentifier.dataRepresentation ?? Data()
  do {
    let j = try JSONEncoder().encode(Saved(args: bootArgs, machineID: id))
    try j.write(to: URL(fileURLWithPath: dir + "/repose-vm.json"))
  } catch { done("write config: \(error)"); return }
  vm.saveMachineStateTo(url: URL(fileURLWithPath: dir + "/vz.state")) { e in
    if let e = e { say("event=save_error code=\((e as NSError).code)"); done("save: \(e.localizedDescription)"); return }
    let sz = (try? FileManager.default.attributesOfItem(atPath: dir + "/vz.state")[.size] as? UInt64) ?? 0
    say(String(format: "event=saved s=%.3f bytes=%llu", now() - t, sz))
    done(nil)
  }
}

// ---------------------------------------------------------------- API ---

struct Req { var method: String; var path: String; var body: Data }

func readRequest(_ fd: Int32) -> Req? {
  var buf = Data()
  var tmp = [UInt8](repeating: 0, count: 65536)
  var headerEnd: Range<Data.Index>? = nil
  while headerEnd == nil {
    let n = tmp.withUnsafeMutableBytes { read(fd, $0.baseAddress!, $0.count) }
    if n <= 0 { return nil }
    buf.append(contentsOf: tmp[0..<n])
    headerEnd = buf.range(of: Data("\r\n\r\n".utf8))
    if buf.count > 1 << 20 { return nil }
  }
  let head = String(decoding: buf[..<headerEnd!.lowerBound], as: UTF8.self)
  let lines = head.components(separatedBy: "\r\n")
  let first = lines[0].split(separator: " ").map(String.init)
  guard first.count >= 2 else { return nil }
  var clen = 0
  for l in lines.dropFirst() {
    let kv = l.split(separator: ":", maxSplits: 1).map { $0.trimmingCharacters(in: .whitespaces) }
    if kv.count == 2 && kv[0].lowercased() == "content-length" { clen = Int(kv[1]) ?? 0 }
  }
  var body = Data(buf[headerEnd!.upperBound...])
  while body.count < clen {
    let n = tmp.withUnsafeMutableBytes { read(fd, $0.baseAddress!, $0.count) }
    if n <= 0 { break }
    body.append(contentsOf: tmp[0..<n])
  }
  return Req(method: first[0], path: first[1], body: body)
}

func respond(_ fd: Int32, _ code: Int, _ body: String = "") {
  let reason = [200: "OK", 204: "No Content", 400: "Bad Request", 404: "Not Found", 405: "Method Not Allowed", 500: "Internal Server Error"][code] ?? "Error"
  var s = "HTTP/1.1 \(code) \(reason)\r\nConnection: close\r\nContent-Length: \(body.utf8.count)\r\n"
  if !body.isEmpty { s += "Content-Type: application/json\r\n" }
  s += "\r\n" + body
  _ = writeAll(fd, Data(s.utf8))
}

func jsonString(_ s: String) -> String {
  String(data: try! JSONSerialization.data(withJSONObject: [s], options: []), encoding: .utf8)!.dropFirst().dropLast().description
}

func info() -> String {
  let st: String = onMain { k in k(stateName()) }
  return "{\"state\":\(jsonString(st)),\"config\":{\"cpus\":{\"boot_vcpus\":\(spec.cpus)},\"memory\":{\"size\":\(spec.memMiB * 1024 * 1024)}},\"runtime\":\"vz\"}"
}

func handleAPI(_ fd: Int32) {
  defer { close(fd) }
  guard let r = readRequest(fd) else { return }
  let verb = r.path.hasPrefix("/api/v1/") ? String(r.path.dropFirst(8)) : r.path
  switch (r.method, verb) {
  case ("GET", "vm.info"): respond(fd, 200, info())
  case ("GET", "vmm.ping"): respond(fd, 200, "{\"version\":\"repose-vm\"}")
  case ("PUT", "vm.pause"):
    let e: String? = onMain { k in
      guard vm.canPause else { k("cannot pause in state \(stateName())"); return }
      vm.pause { r in if case .failure(let e) = r { k(e.localizedDescription) } else { k(nil) } }
    }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { say("event=paused"); respond(fd, 204) }
  case ("PUT", "vm.resume"):
    let e: String? = onMain { k in
      guard vm.canResume else { k("cannot resume in state \(stateName())"); return }
      vm.resume { r in if case .failure(let e) = r { k(e.localizedDescription) } else { k(nil) } }
    }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { say("event=resumed"); respond(fd, 204) }
  case ("PUT", "vm.shutdown"):
    let e: String? = onMain { k in
      guard vm.canStop else { k(nil); return }
      vm.stop { e in k(e?.localizedDescription) }
    }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { say("event=shutdown"); respond(fd, 204) }
  case ("PUT", "vmm.shutdown"):
    respond(fd, 204)
    say("event=vmm_shutdown")
    exit(0)
  case ("PUT", "vm.snapshot"):
    guard let o = try? JSONSerialization.jsonObject(with: r.body) as? [String: Any],
          let u = o["destination_url"] as? String, let url = URL(string: u), url.isFileURL else {
      respond(fd, 400, "{\"error\":\"destination_url must be a file URL\"}"); return
    }
    let e: String? = onMain { k in
      guard vm.state == .paused else { k("the VM must be paused to snapshot, it is \(stateName())"); return }
      save(url.path, k)
    }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { respond(fd, 204) }
  case ("PUT", "vm.net-reconnect"):
    if netFd < 0 { respond(fd, 500, "{\"error\":\"this VM has no switch port\"}"); return }
    if netConnect() { say("event=net_reconnected by=api"); respond(fd, 204) } else { respond(fd, 500, "{\"error\":\"connect to the switch port failed\"}") }
  case ("PUT", "vm.power-button"):
    // The guest's power button: its systemd shuts down in order. The
    // answer says it was pressed; the process ends when the guest has.
    let e: String? = onMain { k in k(pressPower()) }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { say("event=power_button by=api"); respond(fd, 204) }
  case ("PUT", "vm.resize"):
    // Cloud Hypervisor's balloon resize: desired_balloon bytes taken back
    // from the guest, through VZ's traditional balloon.
    guard let o = try? JSONSerialization.jsonObject(with: r.body) as? [String: Any],
          let b = (o["desired_balloon"] as? NSNumber)?.uint64Value else {
      respond(fd, 400, "{\"error\":\"desired_balloon is required\"}"); return
    }
    let e: String? = onMain { k in
      guard let dev = vm.memoryBalloonDevices.first as? VZVirtioTraditionalMemoryBalloonDevice else { k("this VM has no balloon"); return }
      let total = spec.memMiB * 1024 * 1024
      dev.targetVirtualMachineMemorySize = b >= total ? 1024 * 1024 * 1024 : total - b
      k(nil)
    }
    if let e = e { respond(fd, 500, "{\"error\":\(jsonString(e))}") } else { say("event=balloon target_mib=\((spec.memMiB * 1024 * 1024 - b) >> 20)"); respond(fd, 204) }
  case ("PUT", "vm.resize-disk"):
    respond(fd, 500, "{\"error\":\"resize of a running VM's disk is not supported on this host\"}")
  default:
    respond(fd, 404, "{\"error\":\"not supported\"}")
  }
}

// ---------------------------------------------------------------- vsock ---

func handleVsock(_ fd: Int32) {
  var line = Data()
  var b: UInt8 = 0
  while line.count < 64 {
    if read(fd, &b, 1) != 1 { close(fd); return }
    if b == 10 { break }
    line.append(b)
  }
  let w = String(decoding: line, as: UTF8.self).split(separator: " ")
  guard w.count == 2, w[0] == "CONNECT", let port = UInt32(w[1].trimmingCharacters(in: .whitespacesAndNewlines)) else { close(fd); return }
  let conn: VZVirtioSocketConnection? = onMain { k in
    guard vm.state == .running, let dev = vm.socketDevices.first as? VZVirtioSocketDevice else { k(nil); return }
    dev.connect(toPort: port) { r in
      switch r {
      case .success(let c): k(c)
      case .failure: k(nil)
      }
    }
  }
  guard let c = conn else { close(fd); return }
  _ = writeAll(fd, Data("OK \(port)\n".utf8))
  let gfd = c.fileDescriptor
  let lock = NSLock(); var ended = 0
  let end = {
    lock.lock(); ended += 1; let both = ended == 2; lock.unlock()
    if both { close(fd); withExtendedLifetime(c) { c.close() } }
  }
  pump(fd, gfd, onEnd: end)
  pump(gfd, fd, onEnd: end)
}

// Guest-initiated vsock port 5300 (connectors, DECISIONS I-1844, I-1940) and
// port 5301 (opt-in Mac host-localhost port sharing, DECISIONS I-2810):
// matches Cloud Hypervisor's hybrid vsock convention where a guest connection
// to CID 2 port P dials <vsockSocket>_<P> on the host.
let connectorVsockPort: UInt32 = 5300
let hostPortVsockPort: UInt32 = 5301
var connectorVsockListener: VZVirtioSocketListener?
var connectorVsockDelegate: UnixForwardVsockDelegate?
var hostPortVsockListener: VZVirtioSocketListener?
var hostPortVsockDelegate: UnixForwardVsockDelegate?

func connectUnix(_ path: String) -> Int32 {
  let fd = socket(AF_UNIX, SOCK_STREAM, 0)
  guard fd >= 0 else { return -1 }
  var a = sockaddr_un()
  a.sun_family = sa_family_t(AF_UNIX)
  let bytes = Array(path.utf8)
  guard bytes.count < MemoryLayout.size(ofValue: a.sun_path) else { close(fd); return -1 }
  withUnsafeMutablePointer(to: &a.sun_path) {
    $0.withMemoryRebound(to: UInt8.self, capacity: bytes.count + 1) { dst in
      for i in 0..<bytes.count { dst[i] = bytes[i] }
      dst[bytes.count] = 0
    }
  }
  let rc = withUnsafePointer(to: &a) {
    $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
      connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
    }
  }
  if rc != 0 { close(fd); return -1 }
  return fd
}

class UnixForwardVsockDelegate: NSObject, VZVirtioSocketListenerDelegate {
  let targetPath: String
  init(targetPath: String) { self.targetPath = targetPath }

  func listener(_ listener: VZVirtioSocketListener, shouldAcceptNewConnection connection: VZVirtioSocketConnection, from socketDevice: VZVirtioSocketDevice) -> Bool {
    let ufd = connectUnix(targetPath)
    guard ufd >= 0 else { return false }
    let gfd = connection.fileDescriptor
    let lock = NSLock(); var ended = 0
    let end = {
      lock.lock(); ended += 1; let both = ended == 2; lock.unlock()
      if both { close(ufd); withExtendedLifetime(connection) { connection.close() } }
    }
    pump(ufd, gfd, onEnd: end)
    pump(gfd, ufd, onEnd: end)
    return true
  }
}

func startConnectorVsock() {
  guard !spec.vsockSocket.isEmpty else { return }
  let target = spec.vsockSocket + "_\(connectorVsockPort)"
  let del = UnixForwardVsockDelegate(targetPath: target)
  let ln = VZVirtioSocketListener()
  ln.delegate = del
  connectorVsockDelegate = del
  connectorVsockListener = ln
  DispatchQueue.main.async {
    guard let dev = vm.socketDevices.first as? VZVirtioSocketDevice else { return }
    dev.setSocketListener(ln, forPort: connectorVsockPort)
  }
}

func startHostPortVsock() {
  guard !spec.vsockSocket.isEmpty else { return }
  let target = spec.vsockSocket + "_\(hostPortVsockPort)"
  let del = UnixForwardVsockDelegate(targetPath: target)
  let ln = VZVirtioSocketListener()
  ln.delegate = del
  hostPortVsockDelegate = del
  hostPortVsockListener = ln
  DispatchQueue.main.async {
    guard let dev = vm.socketDevices.first as? VZVirtioSocketDevice else { return }
    dev.setSocketListener(ln, forPort: hostPortVsockPort)
  }
}

// ---------------------------------------------------------------- console ---

func startConsole() {
  let out = consoleOut.fileHandleForReading.fileDescriptor
  Thread.detachNewThread {
    var buf = [UInt8](repeating: 0, count: 16384)
    while true {
      let n = buf.withUnsafeMutableBytes { read(out, $0.baseAddress!, $0.count) }
      if n < 0 && errno == EINTR { continue }
      if n <= 0 { return }
      let d = Data(buf[0..<n])
      consoleLock.lock()
      consoleClients = consoleClients.filter { c in
        if writeAll(c, d) { return true }
        close(c)
        return false
      }
      consoleLock.unlock()
    }
  }
  guard !spec.serialSocket.isEmpty else { return }
  let l = listenUnix(spec.serialSocket)
  acceptLoop(l, "serial") { c in
    consoleLock.lock(); consoleClients.append(c); consoleLock.unlock()
    var buf = [UInt8](repeating: 0, count: 4096)
    let inFd = consoleIn.fileHandleForWriting.fileDescriptor
    while true {
      let n = buf.withUnsafeMutableBytes { read(c, $0.baseAddress!, $0.count) }
      if n < 0 && errno == EINTR { continue }
      if n <= 0 { break }
      _ = writeAll(inFd, Data(buf[0..<n]))
    }
  }
}

// Zero-copy scanout (vsock 5402, DECISIONS I-3051) runs in-process on --gpu
// VMs so ReposeScanoutService can read mapped gfxstream host pointers directly.
// Metal and VideoToolbox resources stay unallocated until a guest connects.
var scanoutListener: VZVirtioSocketListener?
var scanoutDelegate: ScanoutVsockDelegate?

func startScanoutVsock() {
  guard spec.gpu else { return }
  guard ProcessInfo.processInfo.environment["REPOSE_SCANOUT_HOST"] != "0" else { return }
  let del = ScanoutVsockDelegate()
  let ln = VZVirtioSocketListener()
  ln.delegate = del
  scanoutDelegate = del
  scanoutListener = ln
  DispatchQueue.main.async {
    guard let dev = vm.socketDevices.first as? VZVirtioSocketDevice else { return }
    dev.setSocketListener(ln, forPort: RSC.port)
    say("event=scanout_vsock_listening port=\(RSC.port)")
  }
}

func startSockets() {
  startScanoutVsock()
  if !spec.vsockSocket.isEmpty {
    acceptLoop(listenUnix(spec.vsockSocket), "vsock", handleVsock)
    startConnectorVsock()
    startHostPortVsock()
  }
  acceptLoop(listenUnix(spec.apiSocket), "api", handleAPI)
}

// ---------------------------------------------------------------- start ---

signal(SIGPIPE, SIG_IGN)
signal(SIGTERM, SIG_IGN)
// SIGTERM is the Mac shutting down, its user logging out, or hostd ending
// the job: the guest shuts down in order if it can within powerWait, which
// is well inside the 60 s launchd gives the job (DECISIONS I-2719).
let powerWait = 20.0
var ending = false
var lateCut: DispatchSourceTimer?
let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
term.setEventHandler {
  let t = now()
  say("event=sigterm state=\(stateName())")
  if !spec.parkDir.isEmpty && (vm.state == .running || vm.state == .paused) {
    let go = { save(spec.parkDir) { e in
      if let e = e { say("event=park_failed reason=\(jsonString(e))"); exit(1) }
      say(String(format: "event=parked s=%.3f", now() - t)); exit(0) } }
    if vm.state == .paused { go() } else { vm.pause { _ in go() } }
    return
  }
  let cut = { if vm.canStop { vm.stop { _ in exit(0) } } else { exit(0) } }
  // A paused guest wrote its files out before it was paused, and cannot
  // hear the button. A second SIGTERM does not wait either.
  if vm.state != .running || ending { cut(); return }
  if let e = pressPower() { say("event=power_button_failed err=\(jsonString(e))"); cut(); return }
  ending = true
  say("event=power_button by=sigterm")
  // Strict: a plain asyncAfter came 2 s late.
  let late = DispatchSource.makeTimerSource(flags: .strict, queue: .main)
  late.schedule(deadline: .now() + powerWait, leeway: .milliseconds(100))
  late.setEventHandler {
    say(String(format: "event=power_cut after_s=%.1f", now() - t))
    cut()
  }
  late.resume()
  lateCut = late
}
term.resume()

startConsole()
let t0 = now()
say("event=launch pid=\(getpid()) restore=\(restoreDir != nil) cpus=\(vmConfig.cpuCount) mem_mib=\(spec.memMiB) gpu=\(spec.gpu) nbd=\(rootIsNBD) net=\(spec.netDir.isEmpty ? "nat" : "switch") shares=\(spec.shares.count) disk=\(spec.diskCache)/\(spec.diskSync)")
if let dir = restoreDir {
  let stateURL = URL(fileURLWithPath: dir + "/vz.state")
  // macOS Virtualization.framework checks the APFS exclusive storage lock
  // inside restoreMachineStateFrom; an immediate --restore after vmm.shutdown
  // can hit VZErrorCode.invalidVirtualMachineConfiguration (code 2) while the
  // exiting XPC helper releases the disk lock (~0.5 s, DECISIONS I-2808).
  func attemptRestore(_ attempt: Int) {
    vm.restoreMachineStateFrom(url: stateURL) { e in
      if let e = e {
        let ns = e as NSError
        if ns.code == 2 && attempt < 6 {
          say("event=restore_storage_retry attempt=\(attempt + 1) code=\(ns.code)")
          DispatchQueue.main.asyncAfter(deadline: .now() + 0.25) {
            attemptRestore(attempt + 1)
          }
          return
        }
        say("event=restore_error code=\(ns.code) msg=\(jsonString(e.localizedDescription))")
        exit(3)
      }
      say(String(format: "event=restored s=%.3f", now() - t0))
      // CH comes up paused after --restore and its API socket answers from
      // then on; hostd resumes it.
      startSockets()
    }
  }
  attemptRestore(0)
} else {
  startSockets()
  vm.start { r in
    switch r {
    case .success: say(String(format: "event=started s=%.3f", now() - t0))
    case .failure(let e): say("event=start_error code=\((e as NSError).code) msg=\(jsonString(e.localizedDescription))"); exit(1)
    }
  }
}
RunLoop.main.run()
