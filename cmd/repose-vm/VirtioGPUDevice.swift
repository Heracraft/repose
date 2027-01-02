// VirtioGPUDevice.swift — macOS 27+ VZCustomVirtioDevice VirtIO-GPU Vulkan 1.4
// implementation for repose-vm --gpu (DECISIONS I-2808).
//
// Exposes a standard VirtIO-GPU PCI device (deviceID = 16, PCI class 0x03/0x80)
// backed by libgfxstream_backend.dylib + libvulkan_kosmickrisp.dylib with:
//   - VIRTIO_GPU_F_VIRGL | RESOURCE_UUID | RESOURCE_BLOB | CONTEXT_INIT
//   - 2 virtqueues (controlq=0, cursorq=1)
//   - VZVirtioSharedMemoryRegion (regionID=1, proportional 4 GiB / 8 GiB BAR)
//   - supportsSaveRestore = true for clean idle vz.state freeze/thaw (refuses save while mapped GPU VRAM is active)

import Darwin
import Foundation
import Virtualization

#if HAS_VZ_CUSTOM_VIRTIO_DEVICE

// MARK: - VirtIO-GPU Wire Protocol Constants (VirtIO Spec 1.3 §5.7)

private let VIRTIO_ID_GPU: UInt16 = 16
private let VIRTIO_GPU_PCI_CLASS: UInt8 = 0x03
private let VIRTIO_GPU_PCI_SUBCLASS: UInt8 = 0x80

private let VIRTIO_GPU_F_VIRGL: UInt32         = 1 << 0
private let VIRTIO_GPU_F_RESOURCE_UUID: UInt32 = 1 << 2
private let VIRTIO_GPU_F_RESOURCE_BLOB: UInt32 = 1 << 3
private let VIRTIO_GPU_F_CONTEXT_INIT: UInt32  = 1 << 4

private let VIRTIO_GPU_SHM_ID_HOST_VISIBLE: UInt8 = 1

private let VIRTIO_GPU_CMD_GET_DISPLAY_INFO: UInt32        = 0x0100
private let VIRTIO_GPU_CMD_RESOURCE_CREATE_2D: UInt32      = 0x0101
private let VIRTIO_GPU_CMD_RESOURCE_UNREF: UInt32          = 0x0102
private let VIRTIO_GPU_CMD_SET_SCANOUT: UInt32             = 0x0103
private let VIRTIO_GPU_CMD_RESOURCE_FLUSH: UInt32          = 0x0104
private let VIRTIO_GPU_CMD_TRANSFER_TO_HOST_2D: UInt32     = 0x0105
private let VIRTIO_GPU_CMD_RESOURCE_ATTACH_BACKING: UInt32 = 0x0106
private let VIRTIO_GPU_CMD_RESOURCE_DETACH_BACKING: UInt32 = 0x0107
private let VIRTIO_GPU_CMD_GET_CAPSET_INFO: UInt32         = 0x0108
private let VIRTIO_GPU_CMD_GET_CAPSET: UInt32              = 0x0109
private let VIRTIO_GPU_CMD_RESOURCE_CREATE_BLOB: UInt32    = 0x010C
private let VIRTIO_GPU_CMD_SET_SCANOUT_BLOB: UInt32        = 0x010D

private let VIRTIO_GPU_CMD_CTX_CREATE: UInt32          = 0x0200
private let VIRTIO_GPU_CMD_CTX_DESTROY: UInt32         = 0x0201
private let VIRTIO_GPU_CMD_CTX_ATTACH_RESOURCE: UInt32 = 0x0202
private let VIRTIO_GPU_CMD_CTX_DETACH_RESOURCE: UInt32 = 0x0203
private let VIRTIO_GPU_CMD_SUBMIT_3D: UInt32           = 0x0207
private let VIRTIO_GPU_CMD_RESOURCE_MAP_BLOB: UInt32   = 0x0208
private let VIRTIO_GPU_CMD_RESOURCE_UNMAP_BLOB: UInt32 = 0x0209

private let VIRTIO_GPU_RESP_OK_NODATA: UInt32        = 0x1100
private let VIRTIO_GPU_RESP_OK_DISPLAY_INFO: UInt32  = 0x1101
private let VIRTIO_GPU_RESP_OK_CAPSET_INFO: UInt32   = 0x1102
private let VIRTIO_GPU_RESP_OK_CAPSET: UInt32        = 0x1103
private let VIRTIO_GPU_RESP_OK_MAP_INFO: UInt32      = 0x1106

private let VIRTIO_GPU_RESP_ERR_UNSPEC: UInt32              = 0x1200
private let VIRTIO_GPU_RESP_ERR_OUT_OF_MEMORY: UInt32       = 0x1201
private let VIRTIO_GPU_RESP_ERR_INVALID_RESOURCE_ID: UInt32 = 0x1203
private let VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER: UInt32   = 0x1205

private let VIRTIO_GPU_FLAG_FENCE: UInt32         = 1 << 0
private let VIRTIO_GPU_FLAG_INFO_RING_IDX: UInt32 = 1 << 1

private let VIRTIO_GPU_CAPSET_GFXSTREAM_VULKAN: UInt32 = 3

// MARK: - Little-Endian Binary Helpers

private extension Data {
  mutating func appendLE<T: FixedWidthInteger>(_ v: T) {
    var le = v.littleEndian
    Swift.withUnsafeBytes(of: &le) { append(contentsOf: $0) }
  }
  func readU32(_ off: Int) -> UInt32 {
    guard off + 4 <= count else { return 0 }
    return subdata(in: off..<(off + 4)).withUnsafeBytes { $0.loadUnaligned(as: UInt32.self).littleEndian }
  }
  func readU64(_ off: Int) -> UInt64 {
    guard off + 8 <= count else { return 0 }
    return subdata(in: off..<(off + 8)).withUnsafeBytes { $0.loadUnaligned(as: UInt64.self).littleEndian }
  }
}

private struct VirtioGPUCtrlHdr {
  var type: UInt32
  var flags: UInt32
  var fenceID: UInt64
  var ctxID: UInt32
  var ringIdx: UInt8

  static let byteSize = 24

  init(from d: Data) {
    type = d.readU32(0)
    flags = d.readU32(4)
    fenceID = d.readU64(8)
    ctxID = d.readU32(16)
    ringIdx = d.count > 20 ? d[20] : 0
  }

  init(type: UInt32, flags: UInt32 = 0, fenceID: UInt64 = 0, ctxID: UInt32 = 0, ringIdx: UInt8 = 0) {
    self.type = type
    self.flags = flags
    self.fenceID = fenceID
    self.ctxID = ctxID
    self.ringIdx = ringIdx
  }

  func encode() -> Data {
    var d = Data(capacity: 24)
    d.appendLE(type)
    d.appendLE(flags)
    d.appendLE(fenceID)
    d.appendLE(ctxID)
    d.append(ringIdx)
    d.append(0); d.append(0); d.append(0)
    return d
  }
}

// MARK: - Serializable VirtIO-GPU State (Stored Inside vz.state)

private struct MappedBlobRecord: Codable {
  var resourceID: UInt32
  var ctxID: UInt32
  var shmOffset: UInt64
  var size: UInt64
  var mapInfo: UInt32
}

private struct VirtioGPUSaveState: Codable {
  var version: Int = 2
  var negotiatedFeaturesSubset0: UInt32
  var activeContexts: [UInt32]
  var mappedBlobs: [MappedBlobRecord]
  var lastFenceID: UInt64
  var savedAtEpoch: Double
}

// MARK: - macOS 27+ VZCustomVirtioDevice VirtIO-GPU Controller

// Spec-compliant KosmicKrisp Vulkan-to-Metal platform flags enabled by default
// when MESA_KK_EXPERIMENTAL is unset (DECISIONS I-3044). Non-strict flags
// (unchecked_*, relaxed_math, fast_minmax, triangle_merge) stay opt-in so
// robustBufferAccess and IEEE-754 compute stay strict for every workload.
// Unrecognized flags are ignored by older stock KosmicKrisp builds.
private let defaultKosmicKrispExperimentalFlags =
  "custom_border,device_barriers,lazy_indirect,split_compute,queue_barriers,two_queues,small_ssbo_alignment,merge_loads,merge_uniforms,small_tiles,submit_priority,texture_builtins"

@available(macOS 27.0, *)
final class ReposeVirtioGPUController: NSObject, VZCustomVirtioDeviceConfigurationDelegate, VZCustomVirtioDeviceDelegate {
  let shmSizeBytes: UInt64
  let gpuLibDir: String
  let deviceQueue = DispatchQueue(label: "run.repose.virtio-gpu", qos: .userInteractive, autoreleaseFrequency: .workItem)

  private weak var device: VZCustomVirtioDevice?
  private var shmRegion: VZVirtioSharedMemoryRegion?
  private var gfx: GfxstreamLibrary?
  private var gfxseqHandle: UnsafeMutableRawPointer? = nil
  private var gfxFeaturesBuf: UnsafeMutablePointer<CChar>? = nil
  private var rendererInited = false

  // Active save/restore directory set by main.swift around save/restore calls.
  private var activeContexts: Set<UInt32> = []
  private var lostContexts: Set<UInt32> = []
  private var lostResources: Set<UInt32> = []
  private var resourceSizes: [UInt32: UInt64] = [:]
  private var resourceBackings: [UInt32: [VZGuestMemoryMapping]] = [:]
  private var resourceIovecs: [UInt32: UnsafeMutableBufferPointer<iovec>] = [:]
  private var mappedBlobs: [UInt32: MappedBlobRecord] = [:]
  private var totalMappedBytes: UInt64 = 0
  private var lastFenceID: UInt64 = 0
  private var restoreCount: UInt64 = 0

  private var pendingGlobalFences: [(fenceID: UInt32, element: VZVirtioQueueElement, resp: Data)] = []
  private var pendingCtxFences: [(ctxID: UInt32, ringIdx: UInt32, fenceID: UInt64, element: VZVirtioQueueElement, resp: Data)] = []

  init(shmSizeMiB: UInt64, gpuLibDir: String) {
    self.shmSizeBytes = shmSizeMiB * 1024 * 1024
    self.gpuLibDir = gpuLibDir
    super.init()
  }

  /// Reports whether any guest process currently holds mapped host-visible GPU
  /// blobs in VZVirtioSharedMemoryRegion. Called on the main queue before
  /// vm.saveMachineStateTo so freeze refuses cleanly instead of risking silent
  /// VRAM corruption or unmapped-SHM guest faults (DECISIONS I-2808).
  func hasActiveGPUMappings() -> Bool {
    return deviceQueue.sync { !mappedBlobs.isEmpty }
  }

  func makeConfiguration() -> VZCustomVirtioDeviceConfiguration {
    let cfg = VZCustomVirtioDeviceConfiguration()
    cfg.deviceID = VIRTIO_ID_GPU
    cfg.pciClassID = VIRTIO_GPU_PCI_CLASS
    cfg.pciSubclassID = VIRTIO_GPU_PCI_SUBCLASS
    cfg.virtioQueueCount = 2 // 0 = controlq, 1 = cursorq
    cfg.optionalFeatures.subset0 = VIRTIO_GPU_F_VIRGL | VIRTIO_GPU_F_RESOURCE_UUID | VIRTIO_GPU_F_RESOURCE_BLOB | VIRTIO_GPU_F_CONTEXT_INIT

    // struct virtio_gpu_config { le32 events_read; le32 events_clear; le32 num_scanouts; le32 num_capsets; }
    var devCfg = Data(capacity: 16)
    devCfg.appendLE(UInt32(0)) // events_read
    devCfg.appendLE(UInt32(0)) // events_clear
    devCfg.appendLE(UInt32(1)) // num_scanouts (1 headless scanout for DRM/KMS compat)
    devCfg.appendLE(UInt32(1)) // num_capsets (GFXSTREAM_VULKAN)
    cfg.deviceSpecificConfiguration = VZVirtioDeviceSpecificConfiguration(configurationData: devCfg)

    let shmCfg = VZVirtioSharedMemoryRegionConfiguration(regionID: VIRTIO_GPU_SHM_ID_HOST_VISIBLE, size: shmSizeBytes)
    cfg.sharedMemoryRegions = [shmCfg]

    cfg.supportsSaveRestore = true
    cfg.provider = VZCustomVirtioDeviceDelegateProvider(deviceQueue: deviceQueue, delegate: self)
    return cfg
  }

  // MARK: - VZCustomVirtioDeviceConfigurationDelegate

  func customVirtioConfiguration(_ deviceConfiguration: VZCustomVirtioDeviceConfiguration, didCreateDevice device: VZCustomVirtioDevice) {
    self.device = device
    self.shmRegion = device.sharedMemoryRegions.first { $0.regionID == VIRTIO_GPU_SHM_ID_HOST_VISIBLE }
    device.delegate = self
    say("event=gpu_device_created shm_mib=\(shmSizeBytes >> 20) has_shm=\(shmRegion != nil)")
  }

  // MARK: - Renderer Initialization

  private func candidateLibPaths() -> [String] {
    var out: [String] = []
    if !gpuLibDir.isEmpty {
      out.append(gpuLibDir + "/libgfxstream_backend.dylib")
    }
    let exeDir = (CommandLine.arguments[0] as NSString).deletingLastPathComponent
    if !exeDir.isEmpty {
      out.append((exeDir as NSString).appendingPathComponent("../lib/libgfxstream_backend.dylib"))
      out.append((exeDir as NSString).appendingPathComponent("libgfxstream_backend.dylib"))
    }
    out.append("/usr/local/lib/libgfxstream_backend.dylib")
    out.append("/opt/homebrew/lib/libgfxstream_backend.dylib")
    return out
  }

  private func ensureRendererInited() {
    guard !rendererInited else { return }
    guard let lib = GfxstreamLibrary(paths: candidateLibPaths()) else {
      say("event=gpu_renderer_missing")
      rendererInited = true
      return
    }
    self.gfx = lib
    let libDir = (lib.path as NSString).deletingLastPathComponent
    let kkPath = libDir + "/libvulkan_kosmickrisp.dylib"
    setenv("ANDROID_EMU_VK_ICD", "kosmickrisp", 1)
    if FileManager.default.fileExists(atPath: kkPath) {
      setenv("ANDROID_EMU_VK_LOADER_PATH", kkPath, 1)
    }
    // Apply strictly spec-compliant KosmicKrisp defaults only when unset so
    // an explicit operator/user MESA_KK_EXPERIMENTAL always wins (I-3044).
    setenv("MESA_KK_EXPERIMENTAL", defaultKosmicKrispExperimentalFlags, 0)

    // Load optional host gfxstream sequence-lock companion dylib once per
    // process when present beside libgfxstream_backend.dylib (I-3044). Keep
    // the handle open for the process lifetime because its hook pointers stay
    // installed in libgfxstream_backend.dylib's table.
    let gfxseqDisable = ProcessInfo.processInfo.environment["REPOSE_GFXSEQ"] == "0"
    let gfxseqPath = libDir + "/librepose-gfxseq.dylib"
    if gfxseqHandle == nil && !gfxseqDisable && FileManager.default.fileExists(atPath: gfxseqPath) {
      if let h = dlopen(gfxseqPath, RTLD_NOW | RTLD_LOCAL) {
        gfxseqHandle = h
        say("event=gpu_gfxseq_loaded")
      } else {
        say("event=gpu_gfxseq_load_failed")
      }
    }

    let cookie = UInt64(UInt(bitPattern: Unmanaged.passUnretained(self).toOpaque()))
    let fenceCB: @convention(c) (UnsafeMutableRawPointer?, UnsafeMutableRawPointer?) -> Void = { u, fPtr in
      guard let u = u, let fPtr = fPtr else { return }
      let me = Unmanaged<ReposeVirtioGPUController>.fromOpaque(u).takeUnretainedValue()
      let f = fPtr.load(as: SRFence.self)
      let ringed = (f.flags & SR_FLAG_FENCE_RING_IDX) != 0
      me.deviceQueue.async {
        if ringed {
          me.completeContextFence(ctxID: f.ctx_id, ringIdx: UInt32(f.ring_idx), fenceID: f.fence_id)
        } else {
          me.completeGlobalFence(UInt32(truncatingIfNeeded: f.fence_id))
        }
      }
    }
    let debugCB: @convention(c) (UnsafeMutableRawPointer?, UnsafeMutableRawPointer?) -> Void = { _, dPtr in
      guard let dPtr = dPtr else { return }
      let d = dPtr.load(as: SRDebug.self)
      if d.debug_type <= 1, let msgPtr = d.message {
        let msg = String(cString: msgPtr)
        if !msg.contains("vkEnumerateInstanceLayerProperties") && !msg.contains("Vulkan 1.0 APIs missing") {
          say("event=gpu_renderer_err code=\(d.debug_type)")
        }
      }
    }
    if gfxFeaturesBuf == nil {
      gfxFeaturesBuf = strdup("VulkanBatchedDescriptorSetUpdate:disabled")
    }
    var params: [SRParam] = [
      SRParam(key: SR_PARAM_USER_DATA, value: cookie),
      SRParam(key: SR_PARAM_RENDERER_FLAGS, value: SR_FLAGS_USE_VK),
      SRParam(key: SR_PARAM_FENCE_CALLBACK, value: UInt64(UInt(bitPattern: unsafeBitCast(fenceCB, to: UnsafeRawPointer.self)))),
      SRParam(key: SR_PARAM_DEBUG_CALLBACK, value: UInt64(UInt(bitPattern: unsafeBitCast(debugCB, to: UnsafeRawPointer.self)))),
      SRParam(key: SR_PARAM_RENDERER_FEATURES, value: UInt64(UInt(bitPattern: gfxFeaturesBuf!)))
    ]
    let paramCount = UInt64(params.count)
    let rc = params.withUnsafeMutableBytes { ptr -> Int32 in
      lib.fnInit(ptr.baseAddress!, paramCount)
    }
    if rc == 0 {
      rendererInited = true
      say("event=gpu_renderer_ready shm_mib=\(shmSizeBytes >> 20)")
    } else {
      say("event=gpu_renderer_init_failed rc=\(rc)")
      self.gfx = nil
      rendererInited = true
    }
  }

  private func stopRenderer() {
    ReposeScanoutService.shared.blobsReset()
    if rendererInited, let g = gfx {
      g.fnTeardown?()
    }
    for (_, iov) in resourceIovecs { iov.deallocate() }
    resourceIovecs.removeAll()
    resourceBackings.removeAll()
    rendererInited = false
  }

  // MARK: - VZCustomVirtioDeviceDelegate Lifecycle & Freeze/Thaw

  func customVirtioDeviceDidAcceptDriverOk(_ device: VZCustomVirtioDevice) {
    let f0 = device.negotiatedFeatures?.subset0 ?? 0
    say(String(format: "event=gpu_driver_ok features=0x%x", f0))
    ensureRendererInited()
  }

  func customVirtioDeviceWillPause(_ device: VZCustomVirtioDevice) {
    say("event=gpu_pause active_ctx=\(activeContexts.count) mapped_blobs=\(mappedBlobs.count)")
  }

  func customVirtioDeviceWillResume(_ device: VZCustomVirtioDevice) {
    say("event=gpu_resume active_ctx=\(activeContexts.count) mapped_blobs=\(mappedBlobs.count)")
    if !rendererInited { ensureRendererInited() }
  }

  func customVirtioDeviceWillReset(_ device: VZCustomVirtioDevice) {
    say("event=gpu_reset active_ctx=\(activeContexts.count) mapped_blobs=\(mappedBlobs.count)")
    ReposeScanoutService.shared.blobsReset()
    for cid in activeContexts { gfx?.fnCtxDestroy(cid) }
    for (rid, rec) in mappedBlobs {
      shmRegion?.unmapMemory(atOffset: rec.shmOffset, size: rec.size) { _ in }
      _ = gfx?.fnResourceUnmap(rid)
    }
    for (rid, _) in resourceSizes { gfx?.fnResourceUnref(rid) }
    for (_, iov) in resourceIovecs { iov.deallocate() }
    for item in pendingGlobalFences {
      item.element.returnToQueue()
    }
    for item in pendingCtxFences {
      item.element.returnToQueue()
    }
    pendingGlobalFences.removeAll()
    pendingCtxFences.removeAll()
    resourceIovecs.removeAll()
    resourceBackings.removeAll()
    activeContexts.removeAll()
    lostContexts.removeAll()
    lostResources.removeAll()
    mappedBlobs.removeAll()
    resourceSizes.removeAll()
    totalMappedBytes = 0
  }

  func customVirtioDeviceWillStop(_ device: VZCustomVirtioDevice) {
    say("event=gpu_stop")
    stopRenderer()
  }

  func customVirtioDeviceSaveState(forRestore device: VZCustomVirtioDevice) -> Data? {
    // Do not run gfxstream's stream_renderer_snapshot: upstream gfxstream
    // snapshot/restore silently corrupts active Vulkan compute/KV-cache state
    // (emitting garbage without VK_ERROR_DEVICE_LOST) and writes multi-GB
    // unencrypted gfxstream_renderer.bin dumps. Instead, record active
    // contexts/blobs so restore fails them closed cleanly while keeping
    // /dev/dri/renderD128 immediately usable for fresh contexts after thaw
    // (DECISIONS I-2808).
    let f0 = device.negotiatedFeatures?.subset0 ?? 0
    let st = VirtioGPUSaveState(
      negotiatedFeaturesSubset0: f0,
      activeContexts: Array(activeContexts).sorted(),
      mappedBlobs: Array(mappedBlobs.values),
      lastFenceID: lastFenceID,
      savedAtEpoch: now()
    )
    guard let encoded = try? JSONEncoder().encode(st) else {
      say("event=gpu_save_state_error reason=encode_failed")
      return nil
    }
    say("event=gpu_save_state bytes=\(encoded.count) active_ctx=\(st.activeContexts.count) mapped_blobs=\(st.mappedBlobs.count)")
    return encoded
  }

  func customVirtioDeviceShouldRestore(_ device: VZCustomVirtioDevice, saveState: Data) -> Bool {
    guard let st = try? JSONDecoder().decode(VirtioGPUSaveState.self, from: saveState) else {
      say("event=gpu_restore_state_error reason=decode_failed")
      return false
    }
    self.device = device
    self.shmRegion = device.sharedMemoryRegions.first { $0.regionID == VIRTIO_GPU_SHM_ID_HOST_VISIBLE }
    self.lastFenceID = st.lastFenceID
    self.restoreCount += 1
    stopRenderer()
    ensureRendererInited()

    activeContexts.removeAll()
    mappedBlobs.removeAll()
    resourceSizes.removeAll()
    totalMappedBytes = 0
    // Mark any pre-freeze contexts and blobs as lost so stale GPU commands
    // fail closed (VIRTIO_GPU_RESP_ERR_UNSPEC -> VK_ERROR_DEVICE_LOST) rather
    // than silently corrupting VRAM, while leaving the virtio-gpu PCI device
    // alive so new processes use /dev/dri/renderD128 immediately after thaw.
    lostContexts = Set(st.activeContexts)
    lostResources = Set(st.mappedBlobs.map { $0.resourceID })
    if !lostContexts.isEmpty || !lostResources.isEmpty {
      say("event=gpu_restore_invalidated lost_ctx=\(lostContexts.count) lost_blobs=\(lostResources.count) restores=\(restoreCount)")
    } else {
      say("event=gpu_restore_clean restores=\(restoreCount)")
    }
    return true
  }

  // MARK: - Virtqueue Dispatch

  func customVirtioDevice(_ device: VZCustomVirtioDevice, didReceiveNotificationFor queue: VZVirtioQueue) {
    while let el = queue.nextElement() {
      if queue.queueIndex == 1 {
        el.returnToQueue()
        continue
      }
      autoreleasepool {
        handleControlCommand(el)
      }
    }
  }

  private func replyAndReturn(_ el: VZVirtioQueueElement, hdr: VirtioGPUCtrlHdr, resp: Data) {
    if (hdr.flags & VIRTIO_GPU_FLAG_FENCE) != 0 {
      lastFenceID = max(lastFenceID, hdr.fenceID)
      if let g = gfx {
        let ringed = (hdr.flags & VIRTIO_GPU_FLAG_INFO_RING_IDX) != 0
        var f = SRFence(flags: SR_FLAG_FENCE | (ringed ? SR_FLAG_FENCE_RING_IDX : 0), fence_id: hdr.fenceID, ctx_id: hdr.ctxID, ring_idx: hdr.ringIdx)
        let rc = withUnsafeBytes(of: &f) { g.fnCreateFence($0.baseAddress!) }
        if rc == 0 {
          if ringed {
            pendingCtxFences.append((hdr.ctxID, UInt32(hdr.ringIdx), hdr.fenceID, el, resp))
          } else {
            pendingGlobalFences.append((UInt32(truncatingIfNeeded: hdr.fenceID), el, resp))
          }
          return
        }
      }
    }
    _ = try? el.write(resp)
    el.returnToQueue()
  }

  private func completeGlobalFence(_ fenceID: UInt32) {
    var keep: [(UInt32, VZVirtioQueueElement, Data)] = []
    for item in pendingGlobalFences {
      if item.fenceID <= fenceID {
        _ = try? item.element.write(item.resp)
        item.element.returnToQueue()
      } else {
        keep.append(item)
      }
    }
    pendingGlobalFences = keep
  }

  private func completeContextFence(ctxID: UInt32, ringIdx: UInt32, fenceID: UInt64) {
    var keep: [(UInt32, UInt32, UInt64, VZVirtioQueueElement, Data)] = []
    for item in pendingCtxFences {
      if item.ctxID == ctxID && item.ringIdx == ringIdx && item.fenceID <= fenceID {
        _ = try? item.element.write(item.resp)
        item.element.returnToQueue()
      } else {
        keep.append(item)
      }
    }
    pendingCtxFences = keep
  }

  private func handleControlCommand(_ el: VZVirtioQueueElement) {
    let avail = el.readBuffersAvailableByteCount
    guard avail >= VirtioGPUCtrlHdr.byteSize,
          let req = try? el.readBytes(withExactLength: avail) else {
      el.returnToQueue()
      return
    }
    let hdr = VirtioGPUCtrlHdr(from: req)
    ensureRendererInited()

    func okNoData() -> Data {
      VirtioGPUCtrlHdr(type: VIRTIO_GPU_RESP_OK_NODATA, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
    }
    func errResp(_ code: UInt32) -> Data {
      VirtioGPUCtrlHdr(type: code, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
    }

    switch hdr.type {
    case VIRTIO_GPU_CMD_GET_DISPLAY_INFO:
      var resp = VirtioGPUCtrlHdr(type: VIRTIO_GPU_RESP_OK_DISPLAY_INFO, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
      resp.appendLE(UInt32(0)); resp.appendLE(UInt32(0))
      resp.appendLE(UInt32(1920)); resp.appendLE(UInt32(1080))
      resp.appendLE(UInt32(1)); resp.appendLE(UInt32(0))
      for _ in 1..<16 { resp.append(Data(count: 24)) }
      replyAndReturn(el, hdr: hdr, resp: resp)

    case VIRTIO_GPU_CMD_GET_CAPSET_INFO:
      let capsetID = VIRTIO_GPU_CAPSET_GFXSTREAM_VULKAN
      var maxVer: UInt32 = 0, maxSize: UInt32 = 0
      gfx?.fnGetCapset(capsetID, &maxVer, &maxSize)
      var resp = VirtioGPUCtrlHdr(type: VIRTIO_GPU_RESP_OK_CAPSET_INFO, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
      resp.appendLE(capsetID)
      resp.appendLE(maxVer)
      resp.appendLE(maxSize)
      resp.appendLE(UInt32(0))
      replyAndReturn(el, hdr: hdr, resp: resp)

    case VIRTIO_GPU_CMD_GET_CAPSET:
      let capsetID = req.readU32(24)
      let capsetVer = req.readU32(28)
      var maxVer: UInt32 = 0, maxSize: UInt32 = 0
      gfx?.fnGetCapset(capsetID, &maxVer, &maxSize)
      var capData = Data(count: Int(maxSize))
      if maxSize > 0 {
        capData.withUnsafeMutableBytes { ptr in
          guard let base = ptr.baseAddress else { return }
          gfx?.fnFillCaps(capsetID, capsetVer, base)
        }
      }
      var resp = VirtioGPUCtrlHdr(type: VIRTIO_GPU_RESP_OK_CAPSET, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
      resp.append(capData)
      replyAndReturn(el, hdr: hdr, resp: resp)

    case VIRTIO_GPU_CMD_CTX_CREATE:
      lostContexts.remove(hdr.ctxID)
      let nlen = Int(req.readU32(24))
      let ctxInit = req.readU32(28)
      let nameData = req.subdata(in: min(32, req.count)..<min(32 + nlen, req.count))
      let name = String(decoding: nameData, as: UTF8.self)
      var rc: Int32 = 0
      if ctxInit != 0, let g = gfx {
        rc = name.withCString { g.fnCtxCreate(hdr.ctxID, UInt32(name.utf8.count), $0, ctxInit) }
      }
      if rc == 0 {
        activeContexts.insert(hdr.ctxID)
        replyAndReturn(el, hdr: hdr, resp: okNoData())
      } else {
        say("event=gpu_ctx_create_err ctx=\(hdr.ctxID) rc=\(rc)")
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
      }

    case VIRTIO_GPU_CMD_CTX_DESTROY:
      if lostContexts.remove(hdr.ctxID) != nil {
        replyAndReturn(el, hdr: hdr, resp: okNoData())
        return
      }
      gfx?.fnCtxDestroy(hdr.ctxID)
      activeContexts.remove(hdr.ctxID)
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_CTX_ATTACH_RESOURCE:
      if lostContexts.contains(hdr.ctxID) {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))
        return
      }
      let resID = req.readU32(24)
      gfx?.fnCtxAttach(Int32(bitPattern: hdr.ctxID), Int32(bitPattern: resID))
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_CTX_DETACH_RESOURCE:
      if lostContexts.contains(hdr.ctxID) {
        replyAndReturn(el, hdr: hdr, resp: okNoData())
        return
      }
      let resID = req.readU32(24)
      gfx?.fnCtxDetach(Int32(bitPattern: hdr.ctxID), Int32(bitPattern: resID))
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_RESOURCE_CREATE_BLOB:
      if lostContexts.contains(hdr.ctxID) {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))
        return
      }
      guard req.count >= 56 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let resID = req.readU32(24)
      lostResources.remove(resID)
      let blobMem = req.readU32(28)
      let blobFlags = req.readU32(32)
      let nrEntriesU32 = req.readU32(36)
      let maxEntries = (req.count - 56) / 16
      guard UInt64(nrEntriesU32) <= UInt64(maxEntries) else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let nrEntries = Int(nrEntriesU32)
      let blobID = req.readU64(40)
      let size = req.readU64(48)

      ReposeScanoutService.shared.kms.unref(resourceID: resID)
      if let oldIov = resourceIovecs.removeValue(forKey: resID) {
        oldIov.deallocate()
      }
      resourceBackings.removeValue(forKey: resID)

      var mappings: [VZGuestMemoryMapping] = []
      var iovs: UnsafeMutableBufferPointer<iovec>? = nil
      if nrEntries > 0, let dev = device {
        let buf = UnsafeMutableBufferPointer<iovec>.allocate(capacity: nrEntries)
        var validCount = 0
        for i in 0..<nrEntries {
          let baseOff = 56 + i * 16
          let addr = req.readU64(baseOff)
          let len = Int(req.readU32(baseOff + 8))
          if len > 0, let m = dev.guestMemoryMapping(atPhysicalAddress: addr, length: len) {
            mappings.append(m)
            buf[validCount] = iovec(iov_base: m.mutableBytes, iov_len: len)
            validCount += 1
          }
        }
        iovs = buf
        resourceBackings[resID] = mappings
        resourceIovecs[resID] = buf
      }

      var rc: Int32 = -1
      if let g = gfx {
        var b = SRBlob(blob_mem: blobMem, blob_flags: blobFlags, blob_id: blobID, size: size)
        rc = withUnsafeBytes(of: &b) { ptr -> Int32 in
          g.fnCreateBlob(hdr.ctxID, resID, ptr.baseAddress!, iovs?.baseAddress, UInt32(mappings.count), nil)
        }
        if rc == 0 {
          resourceSizes[resID] = size
        } else {
          say("event=gpu_create_blob_err res=\(resID) rc=\(rc)")
        }
      }
      if rc != 0 {
        if let failedIov = resourceIovecs.removeValue(forKey: resID) {
          failedIov.deallocate()
        }
        resourceBackings.removeValue(forKey: resID)
      }
      replyAndReturn(el, hdr: hdr, resp: rc == 0 ? okNoData() : errResp(VIRTIO_GPU_RESP_ERR_OUT_OF_MEMORY))

    case VIRTIO_GPU_CMD_RESOURCE_MAP_BLOB:
      guard req.count >= 40 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let resID = req.readU32(24)
      if lostContexts.contains(hdr.ctxID) || lostResources.contains(resID) || mappedBlobs[resID] != nil {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_RESOURCE_ID))
        return
      }
      let shmOffset = req.readU64(32)
      guard let shm = shmRegion, let g = gfx else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))
        return
      }
      var p: UnsafeMutableRawPointer? = nil
      var sz: UInt64 = 0
      let mrc = g.fnResourceMap(resID, &p, &sz)
      let mapSize = sz > 0 ? sz : (resourceSizes[resID] ?? 0)
      guard mrc == 0, let ptr = p, mapSize > 0 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_RESOURCE_ID))
        return
      }
      // Apple Silicon macOS host page size is 16 KiB (0x4000).
      let hostPageMask: UInt64 = 16384 - 1
      let (sumSize, sizeOv) = mapSize.addingReportingOverflow(hostPageMask)
      let alignedMapSize = sumSize & ~hostPageMask
      let (nextTotal, totalOv) = totalMappedBytes.addingReportingOverflow(alignedMapSize)
      let (endOffset, offOv) = shmOffset.addingReportingOverflow(alignedMapSize)
      if sizeOv || totalOv || offOv || nextTotal > shmSizeBytes || endOffset > shm.size {
        _ = g.fnResourceUnmap(resID)
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_OUT_OF_MEMORY))
        return
      }
      var mapInfo: UInt32 = 1
      if let fnInfo = g.fnResourceMapInfo, fnInfo(resID, &mapInfo) == 0 {
        mapInfo &= 0x0f
      }
      if mapInfo == 0 { mapInfo = 1 }
      shm.mapMemory(ptr, atOffset: shmOffset, size: alignedMapSize) { [weak self] err in
        guard let self = self else { return }
        self.deviceQueue.async {
          if err != nil {
            _ = self.gfx?.fnResourceUnmap(resID)
            self.replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_OUT_OF_MEMORY))
            return
          }
          self.mappedBlobs[resID] = MappedBlobRecord(resourceID: resID, ctxID: hdr.ctxID, shmOffset: shmOffset, size: alignedMapSize, mapInfo: mapInfo)
          self.totalMappedBytes += alignedMapSize
          ReposeScanoutService.shared.blobMapped(resourceID: resID, pointer: ptr, length: Int(mapSize))
          var resp = VirtioGPUCtrlHdr(type: VIRTIO_GPU_RESP_OK_MAP_INFO, flags: hdr.flags, fenceID: hdr.fenceID, ctxID: hdr.ctxID, ringIdx: hdr.ringIdx).encode()
          resp.appendLE(mapInfo)
          resp.appendLE(UInt32(0))
          self.replyAndReturn(el, hdr: hdr, resp: resp)
        }
      }

    case VIRTIO_GPU_CMD_RESOURCE_UNMAP_BLOB:
      let resID = req.readU32(24)
      // Wait for any in-flight scanout conversion or slot scan before unmapping.
      ReposeScanoutService.shared.blobWillUnmap(resourceID: resID)
      if lostResources.contains(resID) {
        replyAndReturn(el, hdr: hdr, resp: okNoData())
        return
      }
      guard let rec = mappedBlobs.removeValue(forKey: resID), let shm = shmRegion else {
        _ = gfx?.fnResourceUnmap(resID)
        replyAndReturn(el, hdr: hdr, resp: okNoData())
        return
      }
      totalMappedBytes = totalMappedBytes >= rec.size ? totalMappedBytes - rec.size : 0
      shm.unmapMemory(atOffset: rec.shmOffset, size: rec.size) { [weak self] _ in
        guard let self = self else { return }
        self.deviceQueue.async {
          _ = self.gfx?.fnResourceUnmap(resID)
          self.replyAndReturn(el, hdr: hdr, resp: okNoData())
        }
      }

    case VIRTIO_GPU_CMD_RESOURCE_UNREF:
      let resID = req.readU32(24)
      ReposeScanoutService.shared.blobWillUnmap(resourceID: resID)
      ReposeScanoutService.shared.kms.unref(resourceID: resID)
      if lostResources.remove(resID) != nil {
        replyAndReturn(el, hdr: hdr, resp: okNoData())
        return
      }
      resourceSizes.removeValue(forKey: resID)
      gfx?.fnResourceUnref(resID)
      if let iov = resourceIovecs.removeValue(forKey: resID) { iov.deallocate() }
      resourceBackings.removeValue(forKey: resID)
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_SUBMIT_3D:
      if lostContexts.contains(hdr.ctxID) {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))
        return
      }
      let cmdSize = Int(req.readU32(24))
      let payloadStart = 32
      guard payloadStart + cmdSize <= req.count else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      var rc: Int32 = -1
      if let g = gfx {
        var copy = req.subdata(in: payloadStart..<(payloadStart + cmdSize))
        rc = copy.withUnsafeMutableBytes { ptr -> Int32 in
          guard let base = ptr.baseAddress else { return -1 }
          var cmd = SRCommand(ctx_id: hdr.ctxID, cmd_size: UInt32(cmdSize), cmd: base, num_in_fences: 0, fences: nil)
          return withUnsafeMutableBytes(of: &cmd) { cptr in g.fnSubmitCmd(cptr.baseAddress!) }
        }
      }
      replyAndReturn(el, hdr: hdr, resp: rc == 0 ? okNoData() : errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))

    // 2D scanout (DECISIONS I-3051): guest KMS dumb buffers stream through
    // ReposeScanoutService when an encoder is connected, with zero Metal
    // allocation while no scanout session is active.
    case VIRTIO_GPU_CMD_RESOURCE_CREATE_2D:
      // { hdr(24); le32 resource_id; le32 format; le32 width; le32 height; }
      guard req.count >= 40 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let resID = req.readU32(24)
      ReposeScanoutService.shared.kms.create2D(resourceID: resID, format: req.readU32(28),
                                               width: req.readU32(32), height: req.readU32(36))
      resourceBackings.removeValue(forKey: resID)
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_RESOURCE_ATTACH_BACKING:
      // { hdr(24); le32 resource_id; le32 nr_entries; } + { le64 addr; le32 length; le32 padding; }[]
      guard req.count >= 32 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let resID = req.readU32(24)
      let nrEntriesU32 = req.readU32(28)
      let maxEntries = (req.count - 32) / 16
      guard UInt64(nrEntriesU32) <= UInt64(maxEntries), nrEntriesU32 <= UInt32(KMSScanout.maxBackingEntries) else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      if ReposeScanoutService.shared.kms.hasResource(resID) {
        let n = Int(nrEntriesU32)
        var maps: [VZGuestMemoryMapping] = []
        var entries: [(ptr: UnsafeMutableRawPointer, len: Int)] = []
        if let dev = device {
          maps.reserveCapacity(n)
          entries.reserveCapacity(n)
          for i in 0..<n {
            let off = 32 + i * 16
            let len = Int(req.readU32(off + 8))
            if len > 0, let m = dev.guestMemoryMapping(atPhysicalAddress: req.readU64(off), length: len) {
              maps.append(m)
              entries.append((m.mutableBytes, len))
            }
          }
        }
        // Replace KMS pointers before replacing resourceBackings so in-flight
        // KMS reads finish before ARC releases prior mappings.
        ReposeScanoutService.shared.kms.attachBacking(resourceID: resID, entries: entries)
        resourceBackings[resID] = maps
      }
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_RESOURCE_DETACH_BACKING:
      guard req.count >= 28 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      let resID = req.readU32(24)
      ReposeScanoutService.shared.kms.detachBacking(resourceID: resID)
      resourceBackings.removeValue(forKey: resID)
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_SET_SCANOUT:
      // { hdr(24); rect r(16); le32 scanout_id; le32 resource_id; }
      guard req.count >= 48 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      ReposeScanoutService.shared.kms.setScanout(scanoutID: req.readU32(40), resourceID: req.readU32(44))
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_TRANSFER_TO_HOST_2D:
      // { hdr(24); rect r(16); le64 offset; le32 resource_id; le32 padding; }
      guard req.count >= 56 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      ReposeScanoutService.shared.kms.transfer(resourceID: req.readU32(48), x: req.readU32(24), y: req.readU32(28),
                                               w: req.readU32(32), h: req.readU32(36), offset: req.readU64(40),
                                               device: ReposeScanoutService.shared.activeKMSDevice())
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_RESOURCE_FLUSH:
      // { hdr(24); rect r(16); le32 resource_id; le32 padding; }
      guard req.count >= 48 else {
        replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_INVALID_PARAMETER))
        return
      }
      ReposeScanoutService.shared.kms.flush(resourceID: req.readU32(40))
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    case VIRTIO_GPU_CMD_SET_SCANOUT_BLOB:
      replyAndReturn(el, hdr: hdr, resp: okNoData())

    default:
      replyAndReturn(el, hdr: hdr, resp: errResp(VIRTIO_GPU_RESP_ERR_UNSPEC))
    }
  }
}

#endif
