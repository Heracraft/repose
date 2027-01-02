// ReposeScanout.swift - zero-copy Metal + VideoToolbox scanout bridge inside
// repose-vm (DECISIONS I-3051, docs/interfaces/repose-scanout.md).
//
// Runs in-process beside VirtioGPUDevice.swift because only repose-vm holds the
// host UMA pointers that stream_renderer_resource_map returns for mapped
// gfxstream blobs.
//
// Guest connections arrive on vsock CID 2 port 5402 in three roles:
//   producer  guest Vulkan layer; PRESENT names a staging slot in a mapped
//             gfxstream blob, converted on Metal to NV12 into an IOSurface
//             CVPixelBuffer, then answered with RELEASE.
//   capture   guest streamer capture loop; WAIT_FRAME waits for the next frame.
//   encoder   guest streamer encode loop; CONFIG opens one VTCompressionSession
//             and ENCODE returns Annex-B H.264/HEVC NAL units.
//
// KMSScanout is the second source: guest virtio-gpu 2D dumb buffers land here
// through TRANSFER_TO_HOST_2D and RESOURCE_FLUSH while an encoder is active.
//
// Zero-cost invariant: Metal and VideoToolbox resources stay unallocated until
// a guest connects on vsock 5402, and all GPU buffers/sessions are torn down
// on disconnect. Tenant pixels never touch host disk or host logs.
//
// Lock ordering (strictly acyclic):
//   memLock -> NV12Converter.lock
//   KMSScanout.lock -> NV12Converter.lock
//   stateLock, FrameStore.cond, ScanoutStats.lock, ScanoutConn.wlock, and
//   VTEncoder.cond are leaf locks and never nest into memLock, KMSScanout.lock,
//   or NV12Converter.lock.

import CoreMedia
import CoreVideo
import Darwin
import Foundation
import IOSurface
import Metal
import VideoToolbox
import Virtualization

// MARK: - Wire constants and limits (docs/interfaces/repose-scanout.md)

enum RSC {
  static let magic: UInt32 = 0x3143_5352 // "RSC1"
  static let version: UInt16 = 1
  static let port: UInt32 = 5402
  static let slotTagMagic: UInt64 = 0x3130_4741_5443_5352 // "RSCTAG01"
  static let maxSlots = 4
  static let maxNAL = 8 * 1024 * 1024
  static let maxMessageBody = 4096

  // Resource and concurrency bounds against abusive or misbehaving guests.
  static let maxConnections = 16
  static let maxSwapchainsPerConn = 8
  static let maxSwapchainsTotal = 32
  static let maxInFlightEncodes = 4
  static let maxDimension = 8192
  static let minEncodeDimension = 64
  static let maxPixels = 8192 * 4320 // 8K UHD upper bound
  static let maxStride = 8192 * 4 + 4096
  static let maxSlotBytes = 160 * 1024 * 1024
  static let minBitrateKbps = 1_000
  static let maxBitrateKbps = 250_000
  static let minFPS = 1
  static let maxFPS = 240

  // Per-operation deadlines (never shared across operations).
  // Bounds one capture WAIT_FRAME poll in microseconds.
  static let maxWaitFrameTimeoutUs: UInt32 = 2_000_000
  // Bounds one SC_CREATE tag scan across mapped blobs in nanoseconds.
  static let slotScanBudgetNs: UInt64 = 2_000_000_000
  // Stats emission window in seconds while frames flow.
  static let statsWindowSeconds: Double = 10.0

  static let roleProducer: UInt32 = 1
  static let roleCapture: UInt32 = 2
  static let roleEncoder: UInt32 = 3

  static let msgHello: UInt16 = 1
  static let msgHelloAck: UInt16 = 2
  static let msgScCreate: UInt16 = 10
  static let msgScCreateAck: UInt16 = 11
  static let msgPresent: UInt16 = 12
  static let msgRelease: UInt16 = 13
  static let msgScDestroy: UInt16 = 14
  static let msgWaitFrame: UInt16 = 20
  static let msgFrameReady: UInt16 = 21
  static let msgConfig: UInt16 = 30
  static let msgConfigAck: UInt16 = 31
  static let msgEncode: UInt16 = 32
  static let msgEncoded: UInt16 = 33

  static let ok: UInt32 = 0
  static let errProto: UInt32 = 1
  static let errRole: UInt32 = 2
  static let errResolve: UInt32 = 3
  static let errNoSession: UInt32 = 4
  static let errEncode: UInt32 = 5
  static let errTimeout: UInt32 = 6
  static let errFormat: UInt32 = 7
  static let errBusy: UInt32 = 8

  static let sourceNone: UInt32 = 0
  static let sourceTap: UInt32 = 1
  static let sourceKMS: UInt32 = 2

  static let codecH264: UInt8 = 0
  static let codecHEVC: UInt8 = 1

  static let encodeForceIDR: UInt32 = 1
  static let encodedIDR: UInt32 = 1

  static let capHEVC: UInt32 = 1 << 0
  static let capH264: UInt32 = 1 << 1
  static let capKMS: UInt32 = 1 << 2
  static let capMetalAlias: UInt32 = 1 << 3

  static let headerSize = 16
}

/// Pixel layouts the NV12 kernel reads. Raw values match the Metal `fmt` switch.
enum SourceLayout: UInt32 {
  case bgra8 = 0      // VK B8G8R8A8, virtio-gpu B8G8R8A8 / B8G8R8X8
  case rgba8 = 1      // VK R8G8B8A8, virtio-gpu R8G8B8A8 / R8G8R8X8
  case a2r10g10b10 = 2
  case a2b10g10r10 = 3

  static func fromVkFormat(_ f: UInt32) -> SourceLayout? {
    switch f {
    case 44, 50: return .bgra8
    case 37, 43: return .rgba8
    case 58: return .a2r10g10b10
    case 64: return .a2b10g10r10
    default: return nil
    }
  }
}

private func rscMonotonicNs() -> UInt64 { clock_gettime_nsec_np(CLOCK_UPTIME_RAW) }

private func rscReadExact(_ fd: Int32, _ len: Int) -> Data? {
  guard len >= 0 else { return nil }
  if len == 0 { return Data() }
  var out = Data(count: len)
  var got = 0
  let ok = out.withUnsafeMutableBytes { raw -> Bool in
    guard let base = raw.baseAddress else { return false }
    while got < len {
      let n = read(fd, base + got, len - got)
      if n < 0 && errno == EINTR { continue }
      if n <= 0 { return false }
      got += n
    }
    return true
  }
  return ok ? out : nil
}

private func rscWriteAll(_ fd: Int32, _ data: Data) -> Bool {
  if data.isEmpty { return true }
  return data.withUnsafeBytes { raw -> Bool in
    guard let base = raw.baseAddress else { return true }
    var off = 0
    while off < raw.count {
      let n = write(fd, base + off, raw.count - off)
      if n < 0 && errno == EINTR { continue }
      if n <= 0 { return false }
      off += n
    }
    return true
  }
}

private extension Data {
  func rscU8(_ off: Int) -> UInt8 { self[self.startIndex + off] }
  func rscU16(_ off: Int) -> UInt16 {
    UInt16(self[self.startIndex + off]) | (UInt16(self[self.startIndex + off + 1]) << 8)
  }
  func rscU32(_ off: Int) -> UInt32 {
    var v: UInt32 = 0
    for i in 0..<4 { v |= UInt32(self[self.startIndex + off + i]) << (8 * UInt32(i)) }
    return v
  }
  func rscU64(_ off: Int) -> UInt64 {
    var v: UInt64 = 0
    for i in 0..<8 { v |= UInt64(self[self.startIndex + off + i]) << (8 * UInt64(i)) }
    return v
  }
  mutating func rscPut<T: FixedWidthInteger>(_ v: T) {
    var le = v.littleEndian
    Swift.withUnsafeBytes(of: &le) { append(contentsOf: $0) }
  }
}

// MARK: - Connection

final class ScanoutConn {
  let fd: Int32
  let id: Int
  private let keep: AnyObject?
  private let wlock = NSLock()
  var role: UInt32 = 0
  private var closed = false

  init(fd: Int32, id: Int, keep: AnyObject?) {
    self.fd = fd
    self.id = id
    self.keep = keep
    var one: Int32 = 1
    _ = setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
  }

  @discardableResult
  func send(_ type: UInt16, request: UInt32, body: Data, tail: Data? = nil) -> Bool {
    let totalLen = body.count + (tail?.count ?? 0)
    guard totalLen <= Int(UInt32.max) else { return false }
    var hdr = Data(capacity: RSC.headerSize)
    hdr.rscPut(RSC.magic)
    hdr.rscPut(RSC.version)
    hdr.rscPut(type)
    hdr.rscPut(UInt32(totalLen))
    hdr.rscPut(request)
    wlock.lock()
    defer { wlock.unlock() }
    if closed { return false }
    var ok = rscWriteAll(fd, hdr) && rscWriteAll(fd, body)
    if ok, let t = tail { ok = rscWriteAll(fd, t) }
    return ok
  }

  func readMessage() -> (type: UInt16, request: UInt32, body: Data)? {
    guard let h = rscReadExact(fd, RSC.headerSize),
          h.rscU32(0) == RSC.magic,
          h.rscU16(4) == RSC.version else { return nil }
    let type = h.rscU16(6)
    let lenU32 = h.rscU32(8)
    let req = h.rscU32(12)
    guard lenU32 <= UInt32(RSC.maxMessageBody), let body = rscReadExact(fd, Int(lenU32)) else { return nil }
    return (type, req, body)
  }

  func close() {
    wlock.lock()
    let alreadyClosed = closed
    closed = true
    wlock.unlock()
    if alreadyClosed { return }
    if let c = keep as? VZVirtioSocketConnection {
      c.close()
    } else {
      Darwin.close(fd)
    }
  }
}

// MARK: - Frame store

/// Holds the newest converted NV12 frame. Capture waits on it and encoder
/// encodes whatever is newest, so keepalive re-encodes always produce a valid
/// picture instead of resending a stale P-frame.
final class FrameStore {
  private let cond = NSCondition()
  private(set) var seq: UInt64 = 0
  private var buffer: CVPixelBuffer?
  private var source: UInt32 = RSC.sourceNone
  private var width = 0
  private var height = 0
  private var hostTimeNs: UInt64 = 0
  private var presentRxNs: UInt64 = 0

  @discardableResult
  func publish(_ pb: CVPixelBuffer, source: UInt32, presentRxNs: UInt64 = 0) -> UInt64 {
    cond.lock()
    seq += 1
    buffer = pb
    self.source = source
    width = CVPixelBufferGetWidth(pb)
    height = CVPixelBufferGetHeight(pb)
    hostTimeNs = rscMonotonicNs()
    self.presentRxNs = presentRxNs != 0 ? presentRxNs : hostTimeNs
    let s = seq
    cond.broadcast()
    cond.unlock()
    return s
  }

  func latest() -> (seq: UInt64, buffer: CVPixelBuffer?, source: UInt32) {
    cond.lock()
    defer { cond.unlock() }
    return (seq, buffer, source)
  }

  /// Newest frame plus the host timestamps it was received (PRESENT) and published.
  func latestTimed() -> (seq: UInt64, buffer: CVPixelBuffer?, source: UInt32, presentRxNs: UInt64, publishNs: UInt64) {
    cond.lock()
    defer { cond.unlock() }
    return (seq, buffer, source, presentRxNs, hostTimeNs)
  }

  func wait(after: UInt64, timeoutUs: UInt32) -> (seq: UInt64, source: UInt32, w: Int, h: Int, t: UInt64, ok: Bool) {
    let clamped = min(timeoutUs, RSC.maxWaitFrameTimeoutUs)
    let deadline = Date(timeIntervalSinceNow: Double(clamped) / 1_000_000)
    cond.lock()
    defer { cond.unlock() }
    while seq <= after {
      if !cond.wait(until: deadline) { break }
    }
    return (seq, source, width, height, hostTimeNs, seq > after)
  }

  func clear() {
    cond.lock()
    buffer = nil
    source = RSC.sourceNone
    width = 0
    height = 0
    presentRxNs = 0
    cond.broadcast()
    cond.unlock()
  }
}

// MARK: - Metal NV12 converter

/// BGRA/RGBA/10-bit swapchain pixels in a shared MTLBuffer -> NV12 IOSurface,
/// with bilinear scaling when the stream size differs from the source.
final class NV12Converter {
  static let maxCachedAliases = 64
  static let maxCachedTextures = 16

  static let shaderSource = """
  #include <metal_stdlib>
  using namespace metal;

  struct Params {
    uint srcW, srcH, srcStride, fmt;
    uint dstW, dstH, fullRange, matrix;
    float sx, sy;
  };

  static float3 load_px(device const uchar *src, constant Params &p, uint x, uint y) {
    uint v = *(device const uint *)(src + y * p.srcStride + x * 4);
    float3 c;
    uint4 b8 = uint4(v & 0xff, (v >> 8) & 0xff, (v >> 16) & 0xff, 0);
    uint4 b10 = uint4(v & 0x3ff, (v >> 10) & 0x3ff, (v >> 20) & 0x3ff, 0);
    if (p.fmt == 0) {        // B8G8R8A8: byte0 = B
      c = float3(b8.zyx) / 255.0;
    } else if (p.fmt == 1) { // R8G8B8A8: byte0 = R
      c = float3(b8.xyz) / 255.0;
    } else if (p.fmt == 2) { // A2R10G10B10: B in bits 0-9
      c = float3(b10.zyx) / 1023.0;
    } else {                 // A2B10G10R10: R in bits 0-9
      c = float3(b10.xyz) / 1023.0;
    }
    return c;
  }

  static float3 fetch(device const uchar *src, constant Params &p, uint x, uint y) {
    if (p.srcW == p.dstW && p.srcH == p.dstH) {
      return load_px(src, p, x, y);
    }
    float fx = clamp((float(x) + 0.5) * p.sx - 0.5, 0.0, float(p.srcW - 1));
    float fy = clamp((float(y) + 0.5) * p.sy - 0.5, 0.0, float(p.srcH - 1));
    uint x0 = uint(fx), y0 = uint(fy);
    uint x1 = min(x0 + 1, p.srcW - 1), y1 = min(y0 + 1, p.srcH - 1);
    float ax = fx - float(x0), ay = fy - float(y0);
    float3 top = mix(load_px(src, p, x0, y0), load_px(src, p, x1, y0), ax);
    float3 bot = mix(load_px(src, p, x0, y1), load_px(src, p, x1, y1), ax);
    return mix(top, bot, ay);
  }

  kernel void to_nv12(device const uchar *src [[buffer(0)]],
                      constant Params &p [[buffer(1)]],
                      texture2d<float, access::write> yTex [[texture(0)]],
                      texture2d<float, access::write> uvTex [[texture(1)]],
                      uint2 gid [[thread_position_in_grid]]) {
    uint x = gid.x * 2, y = gid.y * 2;
    if (x >= p.dstW || y >= p.dstH) return;
    float kr = p.matrix == 1 ? 0.2126 : 0.299;
    float kb = p.matrix == 1 ? 0.0722 : 0.114;
    float kg = 1.0 - kr - kb;
    float ys = p.fullRange ? 1.0 : 219.0 / 255.0;
    float yo = p.fullRange ? 0.0 : 16.0 / 255.0;
    float cs = p.fullRange ? 1.0 : 224.0 / 255.0;
    float3 sum = float3(0.0);
    for (uint j = 0; j < 2; j++) {
      for (uint i = 0; i < 2; i++) {
        uint px = min(x + i, p.dstW - 1), py = min(y + j, p.dstH - 1);
        float3 c = fetch(src, p, px, py);
        sum += c;
        float luma = kr * c.r + kg * c.g + kb * c.b;
        yTex.write(float4(yo + luma * ys, 0, 0, 0), uint2(px, py));
      }
    }
    float3 c = sum * 0.25;
    float luma = kr * c.r + kg * c.g + kb * c.b;
    float cb = (c.b - luma) / (2.0 * (1.0 - kb));
    float cr = (c.r - luma) / (2.0 * (1.0 - kr));
    uvTex.write(float4(0.5 + cb * cs, 0.5 + cr * cs, 0, 0), gid);
  }
  """

  struct Params {
    var srcW: UInt32, srcH: UInt32, srcStride: UInt32, fmt: UInt32
    var dstW: UInt32, dstH: UInt32, fullRange: UInt32, matrix: UInt32
    var sx: Float, sy: Float
  }

  let device: MTLDevice
  private let queue: MTLCommandQueue
  private let pso: MTLComputePipelineState
  private let lock = NSLock()
  private var pool: CVPixelBufferPool?
  private var poolKey = (w: 0, h: 0, full: false)
  private var textures: [IOSurfaceID: (y: MTLTexture, uv: MTLTexture)] = [:]
  private var aliases: [UInt32: (base: UnsafeMutableRawPointer, length: Int, buffer: MTLBuffer, delta: Int)] = [:]
  private var staging: MTLBuffer?
  private var _aliasWorks = true
  private var black: CVPixelBuffer?

  var aliasWorks: Bool {
    lock.lock()
    defer { lock.unlock() }
    return _aliasWorks
  }

  init?() {
    var built: (MTLDevice, MTLCommandQueue, MTLComputePipelineState)?
    autoreleasepool {
      guard let dev = MTLCreateSystemDefaultDevice(), let q = dev.makeCommandQueue() else { return }
      do {
        let lib = try dev.makeLibrary(source: NV12Converter.shaderSource, options: nil)
        guard let fn = lib.makeFunction(name: "to_nv12") else { return }
        let pipeline = try dev.makeComputePipelineState(function: fn)
        built = (dev, q, pipeline)
      } catch {
        say("event=scanout_metal_error code=\((error as NSError).code)")
      }
    }
    guard let (dev, q, pipeline) = built else { return nil }
    device = dev
    queue = q
    pso = pipeline
  }

  private static let page = max(4096, Int(getpagesize()))

  /// Creates or reuses an MTLBuffer aliasing a mapped gfxstream blob. Caller
  /// holds memLock, which guards the blob's lifetime across Metal use.
  func alias(resourceID: UInt32, base: UnsafeMutableRawPointer, length: Int) -> (buffer: MTLBuffer, delta: Int)? {
    guard length > 0 else { return nil }
    lock.lock()
    defer { lock.unlock() }
    if let a = aliases[resourceID], a.base == base, a.length == length { return (a.buffer, a.delta) }
    guard _aliasWorks else { return nil }
    let pageMask = UInt(NV12Converter.page - 1)
    let addr = UInt(bitPattern: base)
    let start = addr & ~pageMask
    let delta = Int(addr - start)
    let (rawSpan, ov1) = delta.addingReportingOverflow(length)
    let (paddedSpan, ov2) = rawSpan.addingReportingOverflow(NV12Converter.page - 1)
    guard !ov1, !ov2, paddedSpan > 0 else { return nil }
    let span = paddedSpan & ~Int(pageMask)
    guard let p = UnsafeMutableRawPointer(bitPattern: start),
          let buf = device.makeBuffer(bytesNoCopy: p, length: span, options: .storageModeShared, deallocator: nil) else {
      _aliasWorks = false
      say("event=scanout_alias_unavailable res=\(resourceID) fallback=memcpy")
      return nil
    }
    if aliases.count >= NV12Converter.maxCachedAliases { aliases.removeAll() }
    if aliases.isEmpty { say("event=scanout_alias_ok res=\(resourceID) len=\(length) delta=\(delta)") }
    aliases[resourceID] = (base, length, buf, delta)
    if delta != 0 { say("event=scanout_alias_unaligned res=\(resourceID) delta=\(delta)") }
    return (buf, delta)
  }

  func dropAlias(_ resourceID: UInt32) {
    lock.lock()
    aliases.removeValue(forKey: resourceID)
    lock.unlock()
  }

  func dropAllAliases() {
    lock.lock()
    aliases.removeAll()
    lock.unlock()
  }

  /// Releases session-scoped pixel pools, cached IOSurface textures, staging
  /// buffers, black frame, and blob aliases while keeping the pipeline ready.
  func releaseSessionBuffers() {
    lock.lock()
    pool = nil
    poolKey = (0, 0, false)
    textures.removeAll()
    aliases.removeAll()
    staging = nil
    black = nil
    lock.unlock()
  }

  /// Copies rows into a private staging buffer when Metal refuses to alias
  /// gfxstream pages. Still zero guest CPU copy.
  func stage(_ src: UnsafeRawPointer, bytes: Int) -> MTLBuffer? {
    guard bytes > 0, bytes <= RSC.maxSlotBytes else { return nil }
    lock.lock()
    defer { lock.unlock() }
    if staging == nil || staging!.length < bytes {
      staging = device.makeBuffer(length: bytes, options: .storageModeShared)
    }
    guard let s = staging else { return nil }
    memcpy(s.contents(), src, bytes)
    return s
  }

  private func makePool(w: Int, h: Int, full: Bool) {
    let fmt = full ? kCVPixelFormatType_420YpCbCr8BiPlanarFullRange : kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
    let attrs: [CFString: Any] = [
      kCVPixelBufferPixelFormatTypeKey: fmt,
      kCVPixelBufferWidthKey: w,
      kCVPixelBufferHeightKey: h,
      kCVPixelBufferIOSurfacePropertiesKey: [CFString: Any](),
      kCVPixelBufferMetalCompatibilityKey: true,
    ]
    let poolAttrs: [CFString: Any] = [kCVPixelBufferPoolMinimumBufferCountKey: 6]
    var p: CVPixelBufferPool?
    let st = CVPixelBufferPoolCreate(kCFAllocatorDefault, poolAttrs as CFDictionary, attrs as CFDictionary, &p)
    pool = st == 0 ? p : nil
    poolKey = (w, h, full)
    textures.removeAll()
    black = nil
  }

  private func planes(_ pb: CVPixelBuffer) -> (MTLTexture, MTLTexture)? {
    guard let surfRef = CVPixelBufferGetIOSurface(pb) else { return nil }
    let surf = surfRef.takeUnretainedValue()
    let sid = IOSurfaceGetID(surf)
    if let t = textures[sid] { return (t.y, t.uv) }
    let w = CVPixelBufferGetWidth(pb), h = CVPixelBufferGetHeight(pb)
    guard w >= 2, h >= 2 else { return nil }
    let yd = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .r8Unorm, width: w, height: h, mipmapped: false)
    yd.usage = [.shaderWrite, .shaderRead]
    yd.storageMode = .shared
    let cd = MTLTextureDescriptor.texture2DDescriptor(pixelFormat: .rg8Unorm, width: w / 2, height: h / 2, mipmapped: false)
    cd.usage = [.shaderWrite, .shaderRead]
    cd.storageMode = .shared
    guard let y = device.makeTexture(descriptor: yd, iosurface: surf, plane: 0),
          let uv = device.makeTexture(descriptor: cd, iosurface: surf, plane: 1) else { return nil }
    if textures.count >= NV12Converter.maxCachedTextures { textures.removeAll() }
    textures[sid] = (y, uv)
    return (y, uv)
  }

  /// Converts one frame. Blocks until the GPU completes so the caller can hand
  /// the source slot back to the guest immediately after. Returns the pixel
  /// buffer and GPU time in microseconds.
  func convert(src: MTLBuffer, offset: Int, width: Int, height: Int, stride: Int, layout: SourceLayout,
               dstW: Int, dstH: Int, fullRange: Bool, bt709: Bool) -> (CVPixelBuffer, UInt32)? {
    guard width > 0, height > 0, width <= RSC.maxDimension, height <= RSC.maxDimension,
          stride >= width * 4, (stride & 3) == 0,
          dstW >= 2, dstH >= 2, (dstW & 1) == 0, (dstH & 1) == 0,
          dstW <= RSC.maxDimension, dstH <= RSC.maxDimension else { return nil }
    let (needed, ov) = height.multipliedReportingOverflow(by: stride)
    guard !ov, offset >= 0, needed > 0, offset <= src.length, needed <= src.length - offset else { return nil }

    return autoreleasepool {
      lock.lock()
      if pool == nil || poolKey.w != dstW || poolKey.h != dstH || poolKey.full != fullRange {
        makePool(w: dstW, h: dstH, full: fullRange)
      }
      var pbOut: CVPixelBuffer?
      if let p = pool {
        let st = CVPixelBufferPoolCreatePixelBuffer(kCFAllocatorDefault, p, &pbOut)
        if st != 0 { pbOut = nil }
      }
      guard let pb = pbOut, let tex = planes(pb),
            let cb = queue.makeCommandBuffer(), let enc = cb.makeComputeCommandEncoder() else {
        lock.unlock()
        return nil
      }
      lock.unlock()
      let (yTex, uvTex) = tex
      var prm = Params(srcW: UInt32(width), srcH: UInt32(height), srcStride: UInt32(stride), fmt: layout.rawValue,
                       dstW: UInt32(dstW), dstH: UInt32(dstH), fullRange: fullRange ? 1 : 0, matrix: bt709 ? 1 : 0,
                       sx: Float(width) / Float(dstW), sy: Float(height) / Float(dstH))
      enc.setComputePipelineState(pso)
      enc.setBuffer(src, offset: offset, index: 0)
      enc.setBytes(&prm, length: MemoryLayout<Params>.stride, index: 1)
      enc.setTexture(yTex, index: 0)
      enc.setTexture(uvTex, index: 1)
      let grid = MTLSize(width: (dstW + 1) / 2, height: (dstH + 1) / 2, depth: 1)
      let tg = MTLSize(width: 16, height: 8, depth: 1)
      enc.dispatchThreads(grid, threadsPerThreadgroup: tg)
      enc.endEncoding()
      cb.commit()
      cb.waitUntilCompleted()
      if cb.status != .completed { return nil }
      let rawUs = (cb.gpuEndTime - cb.gpuStartTime) * 1_000_000
      let gpuUs = rawUs.isFinite ? min(Double(UInt32.max), max(0.0, rawUs)) : 0.0
      let us = UInt32(gpuUs)
      let matrix = bt709 ? kCVImageBufferYCbCrMatrix_ITU_R_709_2 : kCVImageBufferYCbCrMatrix_ITU_R_601_4
      CVBufferSetAttachment(pb, kCVImageBufferYCbCrMatrixKey, matrix, .shouldPropagate)
      CVBufferSetAttachment(pb, kCVImageBufferColorPrimariesKey, kCVImageBufferColorPrimaries_ITU_R_709_2, .shouldPropagate)
      CVBufferSetAttachment(pb, kCVImageBufferTransferFunctionKey, kCVImageBufferTransferFunction_ITU_R_709_2, .shouldPropagate)
      return (pb, us)
    }
  }

  /// A black frame for ENCODE requests that arrive before any source frame.
  func blackFrame(width: Int, height: Int, fullRange: Bool) -> CVPixelBuffer? {
    guard width >= 2, height >= 2, (width & 1) == 0, (height & 1) == 0,
          width <= RSC.maxDimension, height <= RSC.maxDimension else { return nil }
    return autoreleasepool {
      lock.lock()
      defer { lock.unlock() }
      if pool == nil || poolKey.w != width || poolKey.h != height || poolKey.full != fullRange {
        makePool(w: width, h: height, full: fullRange)
      }
      if let b = black { return b }
      var out: CVPixelBuffer?
      guard let p = pool,
            CVPixelBufferPoolCreatePixelBuffer(kCFAllocatorDefault, p, &out) == 0,
            let pb = out else { return nil }
      guard CVPixelBufferLockBaseAddress(pb, []) == 0 else { return nil }
      if let y = CVPixelBufferGetBaseAddressOfPlane(pb, 0) {
        memset(y, fullRange ? 0 : 16, CVPixelBufferGetBytesPerRowOfPlane(pb, 0) * CVPixelBufferGetHeightOfPlane(pb, 0))
      }
      if let uv = CVPixelBufferGetBaseAddressOfPlane(pb, 1) {
        memset(uv, 128, CVPixelBufferGetBytesPerRowOfPlane(pb, 1) * CVPixelBufferGetHeightOfPlane(pb, 1))
      }
      _ = CVPixelBufferUnlockBaseAddress(pb, [])
      black = pb
      return pb
    }
  }
}

// MARK: - VideoToolbox encoder

struct EncodeConfig {
  var width: Int
  var height: Int
  var fps: Int
  var bitrateKbps: Int
  var codec: UInt8
  var fullRange: Bool
  var bt709: Bool
}

final class VTEncoder {
  // Burst multiplier over average bitrate per 1 s DataRateLimits window.
  private static let rateLimitFactor: Double = 1.5
  private static let rateLimitWindowSeconds: Double = 1.0

  let config: EncodeConfig
  let bitsPerSecond: Int
  private let cond = NSCondition()
  private var session: VTCompressionSession?
  private var lastPtsUs: Int64 = 0
  private var inFlight = 0
  private var activeSubmissions = 0

  init?(_ cfg: EncodeConfig) {
    config = cfg
    let clampedKbps = max(RSC.minBitrateKbps, min(RSC.maxBitrateKbps, cfg.bitrateKbps))
    let bps = clampedKbps * 1000
    bitsPerSecond = bps

    var createdSession: VTCompressionSession?
    var usedLowLatency = true
    autoreleasepool {
      let codec = cfg.codec == RSC.codecHEVC ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
      func create(lowLatency: Bool) -> VTCompressionSession? {
        var spec: [CFString: Any] = [kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: true]
        if lowLatency { spec[kVTVideoEncoderSpecification_EnableLowLatencyRateControl] = true }
        var s: VTCompressionSession?
        let st = VTCompressionSessionCreate(allocator: kCFAllocatorDefault, width: Int32(cfg.width), height: Int32(cfg.height),
                                            codecType: codec, encoderSpecification: spec as CFDictionary,
                                            imageBufferAttributes: nil, compressedDataAllocator: nil,
                                            outputCallback: nil, refcon: nil, compressionSessionOut: &s)
        return st == noErr ? s : nil
      }
      var lowLatency = true
      var made = create(lowLatency: true)
      if made == nil {
        lowLatency = false
        made = create(lowLatency: false)
      }
      guard let s = made else {
        say("event=scanout_vt_create_failed w=\(cfg.width) h=\(cfg.height) codec=\(cfg.codec)")
        return
      }
      func set(_ key: CFString, _ value: CFTypeRef) {
        let st = VTSessionSetProperty(s, key: key, value: value)
        if st != noErr { say("event=scanout_vt_property_ignored status=\(st)") }
      }
      set(kVTCompressionPropertyKey_RealTime, kCFBooleanTrue)
      set(kVTCompressionPropertyKey_AllowFrameReordering, kCFBooleanFalse)
      if !lowLatency { set(kVTCompressionPropertyKey_MaxFrameDelayCount, 0 as CFNumber) }
      set(kVTCompressionPropertyKey_ExpectedFrameRate, cfg.fps as CFNumber)
      // Guest client requests IDR frames explicitly; disable periodic keyframes.
      set(kVTCompressionPropertyKey_MaxKeyFrameInterval, Int32.max as CFNumber)
      set(kVTCompressionPropertyKey_AverageBitRate, bps as CFNumber)
      let windowBytes = Int(Double(bps) * VTEncoder.rateLimitFactor / 8.0 * VTEncoder.rateLimitWindowSeconds)
      let limits: [NSNumber] = [NSNumber(value: windowBytes), NSNumber(value: VTEncoder.rateLimitWindowSeconds)]
      set(kVTCompressionPropertyKey_DataRateLimits, limits as CFArray)
      if cfg.codec == RSC.codecHEVC {
        set(kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_HEVC_Main_AutoLevel)
      } else {
        set(kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_H264_High_AutoLevel)
        set(kVTCompressionPropertyKey_H264EntropyMode, kVTH264EntropyMode_CABAC)
      }
      set(kVTCompressionPropertyKey_ColorPrimaries, kCVImageBufferColorPrimaries_ITU_R_709_2)
      set(kVTCompressionPropertyKey_TransferFunction, kCVImageBufferTransferFunction_ITU_R_709_2)
      set(kVTCompressionPropertyKey_YCbCrMatrix, cfg.bt709 ? kCVImageBufferYCbCrMatrix_ITU_R_709_2 : kCVImageBufferYCbCrMatrix_ITU_R_601_4)
      _ = VTCompressionSessionPrepareToEncodeFrames(s)
      createdSession = s
      usedLowLatency = lowLatency
    }
    guard let s = createdSession else { return nil }
    session = s
    say("event=scanout_vt_ready w=\(cfg.width) h=\(cfg.height) fps=\(cfg.fps) kbps=\(clampedKbps) codec=\(cfg.codec == RSC.codecHEVC ? "hevc" : "h264") range=\(cfg.fullRange ? "full" : "limited") matrix=\(cfg.bt709 ? "bt709" : "bt601") low_latency=\(usedLowLatency ? 1 : 0)")
  }

  deinit { close() }

  func close() {
    cond.lock()
    let s = session
    session = nil
    while activeSubmissions > 0 { cond.wait() }
    cond.unlock()
    if let s = s {
      _ = VTCompressionSessionCompleteFrames(s, untilPresentationTimeStamp: .invalid)
      VTCompressionSessionInvalidate(s)
    }
  }

  /// Submits one frame. `done` runs on a VideoToolbox thread with Annex-B
  /// bytes, in submission order (no frame reordering).
  func encode(_ pb: CVPixelBuffer, frameIndex: UInt64, forceIDR: Bool,
              done: @escaping (_ status: UInt32, _ data: Data?, _ idr: Bool, _ encodeUs: UInt32) -> Void) {
    let t0 = rscMonotonicNs()
    let codec = config.codec
    var submitStatus: OSStatus = noErr
    var rejectStatus: UInt32?

    autoreleasepool {
      cond.lock()
      guard let s = session else {
        cond.unlock()
        rejectStatus = RSC.errNoSession
        return
      }
      if inFlight >= RSC.maxInFlightEncodes {
        cond.unlock()
        rejectStatus = RSC.errBusy
        return
      }
      inFlight += 1
      activeSubmissions += 1
      // Monotonic host-clock PTS lets VideoToolbox rate control allocate bits
      // according to the real presentation cadence rather than stream nominal fps.
      var us = Int64(t0 / 1000)
      if us <= lastPtsUs { us = lastPtsUs + 1 }
      lastPtsUs = us
      let pts = CMTime(value: CMTimeValue(us), timescale: 1_000_000)
      let props: CFDictionary? = forceIDR ? ([kVTEncodeFrameOptionKey_ForceKeyFrame: true] as CFDictionary) : nil
      // Release cond before calling VideoToolbox so a synchronous outputHandler
      // invocation cannot self-deadlock while close() waits on activeSubmissions.
      cond.unlock()

      submitStatus = VTCompressionSessionEncodeFrame(s, imageBuffer: pb, presentationTimeStamp: pts, duration: .invalid,
                                                     frameProperties: props, infoFlagsOut: nil) { [weak self] status, _, sbuf in
        autoreleasepool {
          if let self = self {
            self.cond.lock()
            self.inFlight = max(0, self.inFlight - 1)
            self.cond.unlock()
          }
          let nowNs = rscMonotonicNs()
          let elapsedNs = nowNs >= t0 ? nowNs - t0 : 0
          let encUs = UInt32(min(UInt64(UInt32.max), elapsedNs / 1000))
          guard status == noErr, let sb = sbuf else {
            done(status == noErr ? RSC.ok : RSC.errEncode, nil, false, encUs)
            return
          }
          let idr = VTEncoder.isKeyframe(sb)
          done(RSC.ok, VTEncoder.annexB(sb, hevc: codec == RSC.codecHEVC, parameterSets: idr), idr, encUs)
        }
      }

      cond.lock()
      if submitStatus != noErr {
        inFlight = max(0, inFlight - 1)
      }
      activeSubmissions -= 1
      if activeSubmissions == 0 { cond.broadcast() }
      cond.unlock()
    }

    if let rej = rejectStatus {
      done(rej, nil, false, 0)
    } else if submitStatus != noErr {
      done(RSC.errEncode, nil, false, 0)
    }
  }

  static func isKeyframe(_ sb: CMSampleBuffer) -> Bool {
    guard let arr = CMSampleBufferGetSampleAttachmentsArray(sb, createIfNecessary: false) as? [[CFString: Any]],
          let first = arr.first else { return true }
    return !((first[kCMSampleAttachmentKey_NotSync] as? Bool) ?? false)
  }

  /// Converts a length-prefixed (AVCC/HVCC) sample to Annex-B, prepending
  /// VPS/SPS/PPS parameter sets on IDR frames.
  static func annexB(_ sb: CMSampleBuffer, hevc: Bool, parameterSets: Bool) -> Data? {
    let start: [UInt8] = [0, 0, 0, 1]
    var out = Data()
    var nalLenSize: Int32 = 4
    if let fmt = CMSampleBufferGetFormatDescription(sb) {
      var count = 0
      let st: OSStatus
      if hevc {
        st = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(fmt, parameterSetIndex: 0, parameterSetPointerOut: nil,
                                                                parameterSetSizeOut: nil, parameterSetCountOut: &count,
                                                                nalUnitHeaderLengthOut: &nalLenSize)
      } else {
        st = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, parameterSetIndex: 0, parameterSetPointerOut: nil,
                                                                parameterSetSizeOut: nil, parameterSetCountOut: &count,
                                                                nalUnitHeaderLengthOut: &nalLenSize)
      }
      if parameterSets && st == noErr && count > 0 {
        for i in 0..<count {
          var p: UnsafePointer<UInt8>?
          var n = 0
          let r = hevc
            ? CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(fmt, parameterSetIndex: i, parameterSetPointerOut: &p,
                                                                 parameterSetSizeOut: &n, parameterSetCountOut: nil,
                                                                 nalUnitHeaderLengthOut: nil)
            : CMVideoFormatDescriptionGetH264ParameterSetAtIndex(fmt, parameterSetIndex: i, parameterSetPointerOut: &p,
                                                                 parameterSetSizeOut: &n, parameterSetCountOut: nil,
                                                                 nalUnitHeaderLengthOut: nil)
          if r == noErr, let pp = p, n > 0, out.count + 4 + n <= RSC.maxNAL {
            out.append(contentsOf: start)
            out.append(pp, count: n)
          }
        }
      }
    }
    guard let bb = CMSampleBufferGetDataBuffer(sb) else { return nil }
    let total = CMBlockBufferGetDataLength(bb)
    guard total > 0, total <= RSC.maxNAL else { return nil }
    let lenSize = Int(nalLenSize)
    guard lenSize >= 1, lenSize <= 4 else { return nil }
    var raw = Data(count: total)
    let cst = raw.withUnsafeMutableBytes { dst -> OSStatus in
      guard let base = dst.baseAddress else { return -1 }
      return CMBlockBufferCopyDataBytes(bb, atOffset: 0, dataLength: total, destination: base)
    }
    guard cst == noErr else { return nil }
    var off = 0
    while off <= total - lenSize {
      var n = 0
      for i in 0..<lenSize { n = (n << 8) | Int(raw[off + i]) }
      off += lenSize
      guard n > 0, n <= total - off else { break }
      guard out.count + 4 + n <= RSC.maxNAL else { return nil }
      out.append(contentsOf: start)
      out.append(raw[off..<(off + n)])
      off += n
    }
    return out.isEmpty ? nil : out
  }
}

// MARK: - virtio-gpu 2D scanout (KMS fallback source)

/// Tracks guest virtio-gpu 2D resources. Keeps only lightweight metadata when
/// no scanout encoder is active (zero Metal allocation). While an encoder is
/// active, TRANSFER_TO_HOST_2D copies damaged rectangles into a bounded shared
/// MTLBuffer shadow and RESOURCE_FLUSH triggers conversion.
final class KMSScanout {
  static let maxResources = 64
  static let maxBackingEntries = 65_536
  static let maxTotalShadowBytes = 256 * 1024 * 1024

  struct Resource {
    var width: Int
    var height: Int
    var layout: SourceLayout
    var backing: [(ptr: UnsafeMutableRawPointer, len: Int)] = []
    var prefix: [Int] = []
    var totalBackingBytes: Int = 0
    var shadow: MTLBuffer?
    var shadowOrder: UInt64 = 0
    var stride: Int { width * 4 }
  }

  let lock = NSLock()
  private var resources: [UInt32: Resource] = [:]
  private var totalShadowBytes = 0
  private var shadowTick: UInt64 = 0
  private(set) var scanoutResource: UInt32 = 0
  var onFlush: (() -> Void)?

  static func layout(virtioFormat f: UInt32) -> SourceLayout? {
    switch f {
    case 1, 2: return .bgra8   // B8G8R8A8, B8G8R8X8 (DRM XRGB8888 on little-endian)
    case 67, 134: return .rgba8 // R8G8B8A8, R8G8B8X8
    default: return nil
    }
  }

  func hasResource(_ resourceID: UInt32) -> Bool {
    lock.lock()
    defer { lock.unlock() }
    return resources[resourceID] != nil
  }

  func create2D(resourceID: UInt32, format: UInt32, width: UInt32, height: UInt32) {
    lock.lock()
    defer { lock.unlock() }
    if let old = resources.removeValue(forKey: resourceID), let s = old.shadow {
      totalShadowBytes = max(0, totalShadowBytes - s.length)
    }
    if scanoutResource == resourceID { scanoutResource = 0 }
    guard resourceID != 0,
          let l = KMSScanout.layout(virtioFormat: format),
          width > 0, height > 0,
          width <= UInt32(RSC.maxDimension), height <= UInt32(RSC.maxDimension),
          UInt64(width) * UInt64(height) <= UInt64(RSC.maxPixels),
          resources.count < KMSScanout.maxResources else { return }
    resources[resourceID] = Resource(width: Int(width), height: Int(height), layout: l)
  }

  func attachBacking(resourceID: UInt32, entries: [(ptr: UnsafeMutableRawPointer, len: Int)]) {
    lock.lock()
    defer { lock.unlock() }
    guard var r = resources[resourceID], entries.count <= KMSScanout.maxBackingEntries else { return }
    var valid: [(ptr: UnsafeMutableRawPointer, len: Int)] = []
    var prefix: [Int] = []
    valid.reserveCapacity(entries.count)
    prefix.reserveCapacity(entries.count)
    var acc = 0
    for e in entries {
      guard e.len > 0 else { continue }
      let (next, ov) = acc.addingReportingOverflow(e.len)
      if ov { break }
      prefix.append(acc)
      valid.append(e)
      acc = next
    }
    r.backing = valid
    r.prefix = prefix
    r.totalBackingBytes = acc
    resources[resourceID] = r
  }

  func detachBacking(resourceID: UInt32) {
    lock.lock()
    if var r = resources[resourceID] {
      r.backing = []
      r.prefix = []
      r.totalBackingBytes = 0
      resources[resourceID] = r
    }
    lock.unlock()
  }

  func unref(resourceID: UInt32) {
    lock.lock()
    if let old = resources.removeValue(forKey: resourceID), let s = old.shadow {
      totalShadowBytes = max(0, totalShadowBytes - s.length)
    }
    if scanoutResource == resourceID { scanoutResource = 0 }
    lock.unlock()
  }

  func reset() {
    lock.lock()
    resources.removeAll()
    totalShadowBytes = 0
    scanoutResource = 0
    lock.unlock()
  }

  /// Drops all allocated shadow MTLBuffers while keeping 2D metadata and
  /// guest backing mappings intact for future streaming sessions.
  func releaseShadows() {
    lock.lock()
    for id in Array(resources.keys) {
      resources[id]?.shadow = nil
    }
    totalShadowBytes = 0
    lock.unlock()
  }

  func setScanout(scanoutID: UInt32, resourceID: UInt32) {
    guard scanoutID == 0 else { return }
    lock.lock()
    scanoutResource = resources[resourceID] != nil ? resourceID : 0
    let active = scanoutResource != 0
    lock.unlock()
    if active { onFlush?() }
  }

  var scanoutSize: (Int, Int) {
    lock.lock()
    defer { lock.unlock() }
    guard let r = resources[scanoutResource] else { return (0, 0) }
    return (r.width, r.height)
  }

  /// Copies `len` bytes starting at linear backing offset `off` into `dst`.
  /// Caller must verify `off >= 0`, `len >= 0`, and `off + len <= r.totalBackingBytes`.
  private static func gather(_ r: Resource, off: Int, len: Int, into dst: UnsafeMutableRawPointer) {
    guard len > 0, off >= 0, !r.backing.isEmpty, off <= r.totalBackingBytes, len <= r.totalBackingBytes - off else { return }
    var lo = 0, hi = r.prefix.count - 1, idx = 0
    while lo <= hi {
      let mid = (lo + hi) / 2
      if r.prefix[mid] <= off { idx = mid; lo = mid + 1 } else { hi = mid - 1 }
    }
    var remaining = len, cursor = off, written = 0
    while remaining > 0 && idx < r.backing.count {
      let e = r.backing[idx]
      let inner = cursor - r.prefix[idx]
      guard inner >= 0, inner <= e.len else { break }
      let n = min(remaining, e.len - inner)
      if n <= 0 { idx += 1; continue }
      memcpy(dst + written, e.ptr + inner, n)
      written += n; cursor += n; remaining -= n; idx += 1
    }
  }

  /// Ensures `r.shadow` exists within `maxTotalShadowBytes`, seeding it from
  /// guest backing so newly-created shadows contain the full current surface.
  private func ensureShadowLocked(_ r: inout Resource, id: UInt32, device: MTLDevice) -> MTLBuffer? {
    if let existing = r.shadow {
      shadowTick += 1
      r.shadowOrder = shadowTick
      return existing
    }
    let need = r.stride * r.height
    guard need > 0, need <= KMSScanout.maxTotalShadowBytes else { return nil }
    while totalShadowBytes + need > KMSScanout.maxTotalShadowBytes {
      var victimID: UInt32?
      var victimOrder = UInt64.max
      for (k, cand) in resources where k != id && k != scanoutResource && cand.shadow != nil {
        if cand.shadowOrder < victimOrder {
          victimOrder = cand.shadowOrder
          victimID = k
        }
      }
      guard let vid = victimID, var v = resources[vid], let vs = v.shadow else { return nil }
      totalShadowBytes = max(0, totalShadowBytes - vs.length)
      v.shadow = nil
      resources[vid] = v
    }
    guard let buf = device.makeBuffer(length: need, options: .storageModeShared) else { return nil }
    if r.totalBackingBytes >= need {
      KMSScanout.gather(r, off: 0, len: need, into: buf.contents())
    } else {
      memset(buf.contents(), 0, need)
    }
    shadowTick += 1
    r.shadow = buf
    r.shadowOrder = shadowTick
    totalShadowBytes += buf.length
    return buf
  }

  func transfer(resourceID: UInt32, x: UInt32, y: UInt32, w: UInt32, h: UInt32, offset: UInt64, device: MTLDevice?) {
    // Zero-cost when no scanout encoder is active: defer shadow allocation
    // until a session actually requests KMS frames.
    guard let dev = device else { return }
    lock.lock()
    defer { lock.unlock() }
    guard var r = resources[resourceID], !r.backing.isEmpty else { return }
    guard let shadow = ensureShadowLocked(&r, id: resourceID, device: dev) else {
      resources[resourceID] = r
      return
    }
    resources[resourceID] = r
    let x0 = min(Int(x), r.width), y0 = min(Int(y), r.height)
    let cw = min(Int(w), r.width - x0), ch = min(Int(h), r.height - y0)
    guard cw > 0, ch > 0 else { return }
    let totalU64 = UInt64(r.totalBackingBytes)
    guard offset <= totalU64 else { return }
    let rowBytes = cw * 4
    let rowBytesU64 = UInt64(rowBytes)
    let strideU64 = UInt64(r.stride)
    for row in 0..<ch {
      // Linux sends offset = y * pitch + x * bpp; host and guest strides match.
      let (rowOff, ov0) = UInt64(row).multipliedReportingOverflow(by: strideU64)
      let (srcU64, ov1) = offset.addingReportingOverflow(rowOff)
      let (srcEnd, ov2) = srcU64.addingReportingOverflow(rowBytesU64)
      guard !ov0, !ov1, !ov2, srcEnd <= totalU64 else { break }
      let dstOff = (y0 + row) * r.stride + x0 * 4
      guard dstOff >= 0, dstOff <= shadow.length, rowBytes <= shadow.length - dstOff else { break }
      KMSScanout.gather(r, off: Int(srcU64), len: rowBytes, into: shadow.contents() + dstOff)
    }
  }

  func flush(resourceID: UInt32) {
    lock.lock()
    let hit = resourceID == scanoutResource && resourceID != 0
    lock.unlock()
    if hit { onFlush?() }
  }

  /// Runs `body` with the scanout shadow while holding `lock`, so a concurrent
  /// UNREF or reset cannot free it mid-conversion.
  func withScanout<T>(device: MTLDevice, _ body: (MTLBuffer, Int, Int, Int, SourceLayout) -> T?) -> T? {
    lock.lock()
    defer { lock.unlock() }
    guard scanoutResource != 0, var r = resources[scanoutResource] else { return nil }
    let shadow: MTLBuffer
    if let existing = r.shadow {
      shadow = existing
    } else if !r.backing.isEmpty, let created = ensureShadowLocked(&r, id: scanoutResource, device: device) {
      resources[scanoutResource] = r
      shadow = created
    } else {
      return nil
    }
    return body(shadow, r.width, r.height, r.stride, r.layout)
  }
}

// MARK: - Stats

private func rscPct(_ xs: [UInt32], _ p: Double) -> UInt32 {
  guard !xs.isEmpty else { return 0 }
  let s = xs.sorted()
  return s[min(s.count - 1, Int(Double(s.count) * p))]
}

/// Per-window timing, logged as event=scanout_stats every 10 s while frames flow.
/// Carries counts, byte sizes, and latencies only; never tenant data.
final class ScanoutStats {
  private static let maxSamples = 2048
  private let lock = NSLock()
  private var convertUs: [UInt32] = []
  private var encodeUs: [UInt32] = []
  private var p2nUs: [UInt32] = []
  private var waitUs: [UInt32] = []
  private var bytes: [UInt32] = []
  private var presents = 0, converted = 0, skipped = 0, encodes = 0, repeats = 0, idrs = 0
  private var windowStart = rscMonotonicNs()
  private var lastSeq: UInt64 = 0

  func reset() {
    lock.lock()
    convertUs.removeAll()
    encodeUs.removeAll()
    p2nUs.removeAll()
    waitUs.removeAll()
    bytes.removeAll()
    presents = 0; converted = 0; skipped = 0; encodes = 0; repeats = 0; idrs = 0
    windowStart = rscMonotonicNs()
    lastSeq = 0
    lock.unlock()
  }

  func present(convertUs us: UInt32?, streamed: Bool) {
    lock.lock()
    presents += 1
    if let u = us {
      converted += 1
      if convertUs.count < ScanoutStats.maxSamples { convertUs.append(u) }
    } else if !streamed {
      skipped += 1
    }
    lock.unlock()
  }

  func encoded(seq: UInt64, encodeUs us: UInt32, presentToNalUs: UInt32, waitUs w: UInt32, bytes n: Int, idr: Bool) {
    lock.lock()
    encodes += 1
    if seq == lastSeq {
      repeats += 1
    } else {
      if p2nUs.count < ScanoutStats.maxSamples { p2nUs.append(presentToNalUs) }
      if waitUs.count < ScanoutStats.maxSamples { waitUs.append(w) }
    }
    lastSeq = seq
    if encodeUs.count < ScanoutStats.maxSamples { encodeUs.append(us) }
    if bytes.count < ScanoutStats.maxSamples { bytes.append(UInt32(min(max(0, n), Int(UInt32.max)))) }
    if idr { idrs += 1 }
    let now = rscMonotonicNs()
    let dt = Double(now >= windowStart ? now - windowStart : 0) / 1e9
    var line: String?
    if dt >= RSC.statsWindowSeconds {
      let kbps = Double(bytes.reduce(0) { $0 + Int($1) }) * 8 / dt / 1000
      line = String(format: "event=scanout_stats window_s=%.1f presents=%d present_fps=%.1f converted=%d skipped=%d encodes=%d encode_fps=%.1f repeats=%d idr=%d convert_us_p50=%u convert_us_p95=%u wait_us_p50=%u wait_us_p95=%u encode_us_p50=%u encode_us_p95=%u present_to_nal_us_p50=%u present_to_nal_us_p95=%u bytes_p50=%u kbps=%.0f",
                    dt, presents, Double(presents) / dt, converted, skipped, encodes, Double(encodes) / dt, repeats, idrs,
                    rscPct(convertUs, 0.5), rscPct(convertUs, 0.95), rscPct(waitUs, 0.5), rscPct(waitUs, 0.95),
                    rscPct(encodeUs, 0.5), rscPct(encodeUs, 0.95), rscPct(p2nUs, 0.5), rscPct(p2nUs, 0.95),
                    rscPct(bytes, 0.5), kbps)
      convertUs.removeAll(); encodeUs.removeAll(); p2nUs.removeAll(); waitUs.removeAll(); bytes.removeAll()
      presents = 0; converted = 0; skipped = 0; encodes = 0; repeats = 0; idrs = 0
      windowStart = now
    }
    lock.unlock()
    if let l = line { say(l) }
  }
}

// MARK: - Service

final class ReposeScanoutService {
  static let shared = ReposeScanoutService()

  private struct Blob {
    var ptr: UnsafeMutableRawPointer
    var length: Int
    var order: UInt64
  }

  private struct Swapchain {
    var width: Int
    var height: Int
    var layout: SourceLayout
    var stride: Int
    var slotBytes: Int
    var slots: [(res: UInt32, off: Int)?]
  }

  private struct SwapKey: Hashable { var conn: Int; var sc: UInt32 }

  /// Held during any read of guest-owned blob memory and while the blob table
  /// changes. VirtioGPUDevice takes it through blobWillUnmap before unmapping,
  /// so a conversion never reads freed gfxstream pages.
  private let memLock = NSLock()
  private var blobs: [UInt32: Blob] = [:]
  private var blobOrder: UInt64 = 0

  /// Leaf lock guarding service state and lazy converter ownership.
  private let stateLock = NSLock()
  private var activeConnections = 0
  private var swapchains: [SwapKey: Swapchain] = [:]
  /// The newest live swapchain owns the stream; presents from any other are
  /// returned without conversion so two Vulkan apps never interleave frames.
  private var owner: SwapKey?
  private var encoderConfig: EncodeConfig?
  private var encoder: VTEncoder?
  private var encoderConn = -1
  private var nextConnID = 1
  private var converter: NV12Converter?
  private var kmsPending = false

  let store = FrameStore()
  let stats = ScanoutStats()
  let kms = KMSScanout()
  private let kmsQueue = DispatchQueue(label: "run.repose.scanout.kms", qos: .userInteractive, autoreleaseFrequency: .workItem)
  private let enabled: Bool

  private init() {
    enabled = ProcessInfo.processInfo.environment["REPOSE_SCANOUT_HOST"] != "0"
    // Zero Metal or VideoToolbox allocations at init; NV12Converter is created
    // lazily when the first guest client opens vsock 5402.
    kms.onFlush = { [weak self] in self?.scheduleKMS() }
  }

  private func currentConverter() -> NV12Converter? {
    stateLock.lock()
    defer { stateLock.unlock() }
    return converter
  }

  /// Lazily initializes Metal when a guest actually opens vsock 5402.
  private func ensureConverter() -> NV12Converter? {
    if let existing = currentConverter() { return existing }
    guard enabled else { return nil }
    guard let created = NV12Converter() else { return nil }
    stateLock.lock()
    let chosen: NV12Converter
    if let existing = converter {
      chosen = existing
    } else if activeConnections > 0 {
      converter = created
      chosen = created
    } else {
      stateLock.unlock()
      return nil
    }
    stateLock.unlock()
    return chosen
  }

  /// Non-nil only while an encoder session is active, so KMS 2D transfers
  /// allocate zero Metal memory when scanout is unused.
  func activeKMSDevice() -> MTLDevice? {
    stateLock.lock()
    defer { stateLock.unlock() }
    guard encoderConfig != nil else { return nil }
    return converter?.device
  }

  // MARK: VMM hooks (virtio-gpu device queue)

  func blobMapped(resourceID: UInt32, pointer: UnsafeMutableRawPointer, length: Int) {
    guard length > 0 else { return }
    memLock.lock()
    blobOrder += 1
    blobs[resourceID] = Blob(ptr: pointer, length: length, order: blobOrder)
    memLock.unlock()
  }

  /// Blocks while a conversion or a slot scan reads this blob.
  func blobWillUnmap(resourceID: UInt32) {
    let conv = currentConverter()
    memLock.lock()
    blobs.removeValue(forKey: resourceID)
    conv?.dropAlias(resourceID)
    memLock.unlock()
  }

  func blobsReset() {
    let conv = currentConverter()
    memLock.lock()
    blobs.removeAll()
    conv?.dropAllAliases()
    memLock.unlock()
    kms.reset()
  }

  // MARK: Arbitration

  private var tapActive: Bool {
    stateLock.lock()
    defer { stateLock.unlock() }
    return swapchains.values.contains { sc in !sc.slots.isEmpty && sc.slots.allSatisfy { $0 != nil } }
  }

  private func scheduleKMS() {
    stateLock.lock()
    guard encoderConfig != nil, converter != nil else {
      stateLock.unlock()
      return
    }
    let already = kmsPending
    kmsPending = true
    stateLock.unlock()
    if already { return }
    kmsQueue.async { [weak self] in self?.convertKMS() }
  }

  private func convertKMS() {
    autoreleasepool {
      stateLock.lock()
      kmsPending = false
      let cfg = encoderConfig
      let conv = converter
      let tap = swapchains.values.contains { sc in !sc.slots.isEmpty && sc.slots.allSatisfy { $0 != nil } }
      stateLock.unlock()
      guard !tap, let cfg = cfg, let conv = conv else { return }
      let res: (CVPixelBuffer, UInt32)? = kms.withScanout(device: conv.device) { buf, w, h, stride, layout in
        conv.convert(src: buf, offset: 0, width: w, height: h, stride: stride, layout: layout,
                     dstW: cfg.width, dstH: cfg.height, fullRange: cfg.fullRange, bt709: cfg.bt709)
      }
      if let r = res { store.publish(r.0, source: RSC.sourceKMS) }
    }
  }

  // MARK: Connections

  @discardableResult
  func accept(fd: Int32, keep: AnyObject?) -> Bool {
    guard enabled else {
      if keep == nil { Darwin.close(fd) }
      return false
    }
    stateLock.lock()
    if activeConnections >= RSC.maxConnections {
      stateLock.unlock()
      say("event=scanout_conn_rejected reason=conn_limit max=\(RSC.maxConnections)")
      if keep == nil { Darwin.close(fd) }
      return false
    }
    activeConnections += 1
    let id = nextConnID
    nextConnID += 1
    stateLock.unlock()

    let conn = ScanoutConn(fd: fd, id: id, keep: keep)
    let t = Thread { [weak self] in self?.serve(conn) }
    t.name = "repose-scanout-\(id)"
    t.qualityOfService = .userInteractive
    t.start()
    return true
  }

  private func serve(_ c: ScanoutConn) {
    defer { finish(c) }
    let roleOK = autoreleasepool { () -> Bool in
      guard let hello = c.readMessage(), hello.type == RSC.msgHello, hello.body.count >= 64 else { return false }
      c.role = hello.body.rscU32(0)
      let ok = [RSC.roleProducer, RSC.roleCapture, RSC.roleEncoder].contains(c.role)
      var ack = Data()
      ack.rscPut(ok ? RSC.ok : RSC.errRole)
      var caps = RSC.capHEVC | RSC.capH264 | RSC.capKMS
      if ok, let conv = ensureConverter(), conv.aliasWorks { caps |= RSC.capMetalAlias }
      ack.rscPut(caps)
      let (kw, kh) = kms.scanoutSize
      ack.rscPut(UInt32(kw))
      ack.rscPut(UInt32(kh))
      ack.rscPut(rscMonotonicNs())
      ack.rscPut(UInt32(tapActive ? 1 : 0))
      ack.rscPut(UInt32(0))
      _ = c.send(RSC.msgHelloAck, request: hello.request, body: ack)
      if ok { say("event=scanout_conn id=\(c.id) role=\(c.role)") }
      return ok
    }
    guard roleOK else { return }
    while true {
      let keepGoing = autoreleasepool { () -> Bool in
        guard let m = c.readMessage() else { return false }
        switch c.role {
        case RSC.roleProducer: return producer(c, m.type, m.request, m.body)
        case RSC.roleCapture: return capture(c, m.type, m.request, m.body)
        default: return encoderMessage(c, m.type, m.request, m.body)
        }
      }
      if !keepGoing { break }
    }
  }

  private func finish(_ c: ScanoutConn) {
    autoreleasepool {
      stateLock.lock()
      activeConnections = max(0, activeConnections - 1)
      let before = swapchains.count
      swapchains = swapchains.filter { $0.key.conn != c.id }
      if let o = owner, o.conn == c.id { owner = swapchains.keys.max { $0.conn < $1.conn } }
      let dropped = before - swapchains.count
      var closeEncoder: VTEncoder?
      if encoderConn == c.id {
        closeEncoder = encoder
        encoder = nil
        encoderConfig = nil
        encoderConn = -1
      }
      var teardownConv: NV12Converter?
      var sessionConv: NV12Converter?
      if activeConnections == 0 {
        teardownConv = converter
        converter = nil
        kmsPending = false
      } else if closeEncoder != nil {
        sessionConv = converter
      }
      stateLock.unlock()

      closeEncoder?.close()
      c.close()
      if let conv = teardownConv ?? sessionConv {
        memLock.lock()
        conv.releaseSessionBuffers()
        memLock.unlock()
      }
      if teardownConv != nil || closeEncoder != nil {
        stateLock.lock()
        let noActiveEncoder = encoderConfig == nil
        stateLock.unlock()
        if noActiveEncoder {
          kms.releaseShadows()
          store.clear()
          stats.reset()
        }
      }
      say("event=scanout_conn_end id=\(c.id) role=\(c.role) swapchains_dropped=\(dropped)")
      if dropped > 0 && closeEncoder == nil && teardownConv == nil { scheduleKMS() }
    }
  }

  // MARK: Producer

  private func producer(_ c: ScanoutConn, _ type: UInt16, _ req: UInt32, _ b: Data) -> Bool {
    switch type {
    case RSC.msgScCreate where b.count >= 32 + 16 * RSC.maxSlots:
      let scID = b.rscU32(0)
      let wU32 = b.rscU32(4), hU32 = b.rscU32(8)
      let fmt = b.rscU32(12), strideU32 = b.rscU32(16)
      let slotCountU32 = b.rscU32(20)
      let slotBytesU64 = b.rscU64(24)

      var ackBody = Data()
      guard let layout = SourceLayout.fromVkFormat(fmt),
            wU32 > 0, hU32 > 0,
            wU32 <= UInt32(RSC.maxDimension), hU32 <= UInt32(RSC.maxDimension),
            UInt64(wU32) * UInt64(hU32) <= UInt64(RSC.maxPixels),
            slotCountU32 >= 1, slotCountU32 <= UInt32(RSC.maxSlots),
            strideU32 <= UInt32(RSC.maxStride),
            (strideU32 & 3) == 0,
            UInt64(strideU32) >= UInt64(wU32) * 4,
            slotBytesU64 <= UInt64(RSC.maxSlotBytes),
            slotBytesU64 >= UInt64(strideU32) * UInt64(hU32) else {
        ackBody.rscPut(scID); ackBody.rscPut(RSC.errFormat); ackBody.rscPut(UInt32(0)); ackBody.rscPut(UInt32(0))
        return c.send(RSC.msgScCreateAck, request: req, body: ackBody)
      }

      let w = Int(wU32), h = Int(hU32), stride = Int(strideU32)
      let n = Int(slotCountU32), slotBytes = Int(slotBytesU64)
      var hints: [UInt32] = []
      var nonces: [UInt64: Int] = [:]
      for i in 0..<n {
        hints.append(b.rscU32(32 + 16 * i))
        let nonce = b.rscU64(32 + 16 * i + 8)
        if nonces[nonce] != nil {
          ackBody.rscPut(scID); ackBody.rscPut(RSC.errFormat); ackBody.rscPut(UInt32(0)); ackBody.rscPut(UInt32(0))
          return c.send(RSC.msgScCreateAck, request: req, body: ackBody)
        }
        nonces[nonce] = i
      }

      let key = SwapKey(conn: c.id, sc: scID)
      stateLock.lock()
      let isUpdate = swapchains[key] != nil
      let connCount = swapchains.keys.filter { $0.conn == c.id }.count
      let overCap = !isUpdate && (connCount >= RSC.maxSwapchainsPerConn || swapchains.count >= RSC.maxSwapchainsTotal)
      stateLock.unlock()
      if overCap {
        ackBody.rscPut(scID); ackBody.rscPut(RSC.errBusy); ackBody.rscPut(UInt32(0)); ackBody.rscPut(UInt32(0))
        return c.send(RSC.msgScCreateAck, request: req, body: ackBody)
      }

      let t0 = rscMonotonicNs()
      let found = resolveSlots(nonces: nonces, hints: hints, slotBytes: slotBytes)
      let nowNs = rscMonotonicNs()
      let scanUs = UInt32(min(UInt64(UInt32.max), (nowNs >= t0 ? nowNs - t0 : 0) / 1000))
      var mask: UInt32 = 0
      var slots: [(res: UInt32, off: Int)?] = Array(repeating: nil, count: n)
      for (i, loc) in found { slots[i] = loc; mask |= 1 << UInt32(i) }
      let all = mask == (UInt32(1) << UInt32(n)) - 1
      if all {
        stateLock.lock()
        let isUpdate2 = swapchains[key] != nil
        let connCount2 = swapchains.keys.filter { $0.conn == c.id }.count
        let stillAllowed = isUpdate2 || (connCount2 < RSC.maxSwapchainsPerConn && swapchains.count < RSC.maxSwapchainsTotal)
        if stillAllowed {
          swapchains[key] = Swapchain(width: w, height: h, layout: layout, stride: stride, slotBytes: slotBytes, slots: slots)
          owner = key
        }
        stateLock.unlock()
        if !stillAllowed {
          ackBody.rscPut(scID); ackBody.rscPut(RSC.errBusy); ackBody.rscPut(UInt32(0)); ackBody.rscPut(scanUs)
          return c.send(RSC.msgScCreateAck, request: req, body: ackBody)
        }
      }
      say("event=scanout_sc_create conn=\(c.id) sc=\(scID) w=\(w) h=\(h) fmt=\(fmt) slots=\(n) resolved=\(mask) scan_us=\(scanUs)")
      ackBody.rscPut(scID); ackBody.rscPut(all ? RSC.ok : RSC.errResolve); ackBody.rscPut(mask); ackBody.rscPut(scanUs)
      return c.send(RSC.msgScCreateAck, request: req, body: ackBody)

    case RSC.msgPresent where b.count >= 32:
      let rxNs = rscMonotonicNs()
      let scID = b.rscU32(0), slotU32 = b.rscU32(4), pseq = b.rscU64(8)
      let slot = Int(slotU32)
      stateLock.lock()
      let key = SwapKey(conn: c.id, sc: scID)
      let sc = swapchains[key]
      let cfg = owner == key ? encoderConfig : nil
      let conv = converter
      stateLock.unlock()
      var status = RSC.ok
      var convertUs: UInt32 = 0
      var frameSeq: UInt64 = 0
      if let sc = sc, slot >= 0, slot < sc.slots.count, let loc = sc.slots[slot] {
        // Nobody streams: hand the slot straight back, spend no GPU time.
        if let cfg = cfg, let conv = conv {
          let result = convertSlot(conv, sc, loc, cfg)
          status = result.status
          convertUs = result.us
          if let pb = result.buffer { frameSeq = store.publish(pb, source: RSC.sourceTap, presentRxNs: rxNs) }
          stats.present(convertUs: result.buffer != nil ? convertUs : nil, streamed: true)
        } else {
          stats.present(convertUs: nil, streamed: false)
        }
      } else {
        status = RSC.errResolve
      }
      var rel = Data()
      rel.rscPut(scID); rel.rscPut(slotU32); rel.rscPut(pseq)
      rel.rscPut(status); rel.rscPut(convertUs); rel.rscPut(frameSeq)
      return c.send(RSC.msgRelease, request: req, body: rel)

    case RSC.msgScDestroy where b.count >= 4:
      stateLock.lock()
      let key = SwapKey(conn: c.id, sc: b.rscU32(0))
      swapchains.removeValue(forKey: key)
      if owner == key { owner = swapchains.keys.max { $0.conn < $1.conn } }
      stateLock.unlock()
      scheduleKMS()
      return true

    default:
      return false
    }
  }

  /// Converts one staging slot while holding memLock, so the VMM cannot
  /// unmap the blob under the GPU read.
  private func convertSlot(_ conv: NV12Converter, _ sc: Swapchain, _ loc: (res: UInt32, off: Int),
                           _ cfg: EncodeConfig) -> (status: UInt32, us: UInt32, buffer: CVPixelBuffer?) {
    memLock.lock()
    defer { memLock.unlock() }
    guard let blob = blobs[loc.res],
          loc.off >= 0, sc.slotBytes > 0,
          sc.slotBytes <= blob.length,
          loc.off <= blob.length - sc.slotBytes else { return (RSC.errResolve, 0, nil) }
    var src: MTLBuffer?
    var off = 0
    if let a = conv.alias(resourceID: loc.res, base: blob.ptr, length: blob.length) {
      let (candOff, ov) = a.delta.addingReportingOverflow(loc.off)
      if !ov, candOff >= 0, sc.slotBytes <= a.buffer.length, candOff <= a.buffer.length - sc.slotBytes {
        src = a.buffer
        off = candOff
      }
    }
    if src == nil, let s = conv.stage(UnsafeRawPointer(blob.ptr + loc.off), bytes: sc.slotBytes) {
      src = s
      off = 0
    }
    guard let buf = src,
          let r = conv.convert(src: buf, offset: off, width: sc.width, height: sc.height, stride: sc.stride,
                               layout: sc.layout, dstW: cfg.width, dstH: cfg.height,
                               fullRange: cfg.fullRange, bt709: cfg.bt709) else { return (RSC.errEncode, 0, nil) }
    return (RSC.ok, r.1, r.0)
  }

  /// Finds each slot's 16-byte tag inside mapped blobs. Hinted blobs scan
  /// first, then newest blobs, stopping at `RSC.slotScanBudgetNs` (2 s).
  /// memLock is taken per blob so a guest unmap never waits on a full scan.
  private func resolveSlots(nonces: [UInt64: Int], hints: [UInt32], slotBytes: Int) -> [Int: (res: UInt32, off: Int)] {
    guard slotBytes >= 16 else { return [:] }
    var found: [Int: (res: UInt32, off: Int)] = [:]
    memLock.lock()
    var order = blobs.filter { $0.value.length >= slotBytes }.sorted { $0.value.order > $1.value.order }.map { $0.key }
    memLock.unlock()
    let hinted = Set(hints.filter { $0 != 0 })
    order = order.filter { hinted.contains($0) } + order.filter { !hinted.contains($0) }
    let startNs = rscMonotonicNs()
    for res in order {
      let nowNs = rscMonotonicNs()
      if found.count == nonces.count || (nowNs >= startNs && nowNs - startNs > RSC.slotScanBudgetNs) { break }
      memLock.lock()
      if let blob = blobs[res], blob.length >= slotBytes {
        let base = UnsafeRawPointer(blob.ptr)
        let maxOff = blob.length - slotBytes
        var off = 0
        while off <= maxOff {
          if base.loadUnaligned(fromByteOffset: off, as: UInt64.self) == RSC.slotTagMagic,
             let slot = nonces[base.loadUnaligned(fromByteOffset: off + 8, as: UInt64.self)] {
            found[slot] = (res, off)
            if found.count == nonces.count { break }
          }
          off += 64
        }
      }
      memLock.unlock()
    }
    return found
  }

  // MARK: Capture

  private func capture(_ c: ScanoutConn, _ type: UInt16, _ req: UInt32, _ b: Data) -> Bool {
    guard type == RSC.msgWaitFrame, b.count >= 16 else { return false }
    let r = store.wait(after: b.rscU64(0), timeoutUs: min(b.rscU32(8), RSC.maxWaitFrameTimeoutUs))
    var body = Data()
    body.rscPut(r.seq)
    body.rscPut(r.ok ? RSC.ok : RSC.errTimeout)
    body.rscPut(r.source)
    body.rscPut(UInt32(r.w))
    body.rscPut(UInt32(r.h))
    body.rscPut(r.t)
    return c.send(RSC.msgFrameReady, request: req, body: body)
  }

  // MARK: Encoder

  private func encoderMessage(_ c: ScanoutConn, _ type: UInt16, _ req: UInt32, _ b: Data) -> Bool {
    switch type {
    case RSC.msgConfig where b.count >= 24:
      let wU32 = b.rscU32(0) & ~UInt32(1)
      let hU32 = b.rscU32(4) & ~UInt32(1)
      let fps = max(RSC.minFPS, min(RSC.maxFPS, Int(b.rscU32(8))))
      let bitrateKbps = max(RSC.minBitrateKbps, min(RSC.maxBitrateKbps, Int(b.rscU32(12))))
      let codec = b.rscU8(16)
      let fullRange = b.rscU8(17) != 0
      let bt709 = b.rscU8(18) != 0

      var status = RSC.ok
      var enc: VTEncoder?
      let dimsOK = wU32 >= UInt32(RSC.minEncodeDimension) && hU32 >= UInt32(RSC.minEncodeDimension) &&
                   wU32 <= UInt32(RSC.maxDimension) && hU32 <= UInt32(RSC.maxDimension) &&
                   UInt64(wU32) * UInt64(hU32) <= UInt64(RSC.maxPixels)
      let codecOK = codec == RSC.codecH264 || codec == RSC.codecHEVC
      let cfg = EncodeConfig(width: Int(wU32), height: Int(hU32), fps: fps,
                             bitrateKbps: bitrateKbps, codec: codec, fullRange: fullRange, bt709: bt709)
      if !dimsOK || !codecOK {
        status = RSC.errFormat
      } else if ensureConverter() == nil {
        status = RSC.errEncode
      } else if let e = VTEncoder(cfg) {
        enc = e
      } else {
        status = RSC.errEncode
      }
      stateLock.lock()
      let old = encoder
      if status == RSC.ok {
        encoder = enc
        encoderConfig = cfg
        encoderConn = c.id
      }
      stateLock.unlock()
      if status == RSC.ok { old?.close() }
      var body = Data()
      body.rscPut(status)
      var caps = RSC.capHEVC | RSC.capH264 | RSC.capKMS
      if currentConverter()?.aliasWorks == true { caps |= RSC.capMetalAlias }
      body.rscPut(caps)
      let sent = c.send(RSC.msgConfigAck, request: req, body: body)
      if status == RSC.ok { scheduleKMS() }
      return sent

    case RSC.msgEncode where b.count >= 24:
      let frameIndex = b.rscU64(0)
      let forceIDR = (b.rscU32(16) & RSC.encodeForceIDR) != 0
      stateLock.lock()
      let enc = encoderConn == c.id ? encoder : nil
      let conv = converter
      stateLock.unlock()
      guard let e = enc else {
        return sendEncoded(c, req, frameIndex, 0, RSC.errNoSession, nil, false, 0)
      }
      let reqNs = rscMonotonicNs()
      let latest = store.latestTimed()
      var frame = latest.buffer
      if let f = frame, CVPixelBufferGetWidth(f) != e.config.width || CVPixelBufferGetHeight(f) != e.config.height {
        frame = nil // converted for an older session size
      }
      if frame == nil {
        frame = conv?.blackFrame(width: e.config.width, height: e.config.height, fullRange: e.config.fullRange)
      }
      guard let pb = frame else {
        return sendEncoded(c, req, frameIndex, 0, RSC.errEncode, nil, false, 0)
      }
      let seq = latest.seq
      let presentRx = latest.presentRxNs
      let waitNs = reqNs >= latest.publishNs ? reqNs - latest.publishNs : 0
      let waitUs = UInt32(min(UInt64(UInt32.max), waitNs / 1000))
      e.encode(pb, frameIndex: frameIndex, forceIDR: forceIDR) { [weak self] status, data, idr, us in
        guard let self = self else { return }
        _ = self.sendEncoded(c, req, frameIndex, seq, status, data, idr, us)
        if status == RSC.ok, let d = data {
          let doneNs = rscMonotonicNs()
          let p2nNs = (presentRx != 0 && doneNs >= presentRx) ? (doneNs - presentRx) : 0
          let p2n = UInt32(min(UInt64(UInt32.max), p2nNs / 1000))
          self.stats.encoded(seq: seq, encodeUs: us, presentToNalUs: p2n, waitUs: waitUs, bytes: d.count, idr: idr)
        }
      }
      return true

    default:
      return false
    }
  }

  @discardableResult
  private func sendEncoded(_ c: ScanoutConn, _ req: UInt32, _ frameIndex: UInt64, _ seq: UInt64, _ status: UInt32,
                           _ data: Data?, _ idr: Bool, _ us: UInt32) -> Bool {
    var body = Data()
    body.rscPut(frameIndex)
    body.rscPut(seq)
    body.rscPut(data == nil && status == RSC.ok ? RSC.errEncode : status)
    body.rscPut(idr ? RSC.encodedIDR : 0)
    body.rscPut(us)
    body.rscPut(UInt32(data?.count ?? 0))
    return c.send(RSC.msgEncoded, request: req, body: body, tail: data)
  }
}

// MARK: - vsock 5402 listener

final class ScanoutVsockDelegate: NSObject, VZVirtioSocketListenerDelegate {
  func listener(_ listener: VZVirtioSocketListener, shouldAcceptNewConnection connection: VZVirtioSocketConnection,
                from socketDevice: VZVirtioSocketDevice) -> Bool {
    return ReposeScanoutService.shared.accept(fd: connection.fileDescriptor, keep: connection)
  }
}
