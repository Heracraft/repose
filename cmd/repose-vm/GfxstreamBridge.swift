// GfxstreamBridge.swift — Dynamic C-ABI loader for libgfxstream_backend.dylib
// backed by KosmicKrisp (Vulkan 1.4 over Metal) for repose-vm --gpu
// (DECISIONS I-2808).
//
// Loaded via dlopen only when --gpu is passed on macOS 27+, so standard CPU
// machines incur zero GPU initialization or memory overhead.

import Darwin
import Foundation

// Exact arm64 C ABI struct mirrors for gfxstream/virtio-gpu-gfxstream-renderer.h.
struct SRParam {
  var key: UInt64
  var value: UInt64
}

struct SRFence {
  var flags: UInt32
  var _pad0: UInt32 = 0
  var fence_id: UInt64
  var ctx_id: UInt32
  var ring_idx: UInt8
  var _pad1: UInt8 = 0
  var _pad2: UInt8 = 0
  var _pad3: UInt8 = 0
}

struct SRDebug {
  var debug_type: UInt32
  var _pad0: UInt32 = 0
  var message: UnsafePointer<CChar>?
}

struct SRCommand {
  var ctx_id: UInt32
  var cmd_size: UInt32
  var cmd: UnsafeMutableRawPointer?
  var num_in_fences: UInt32
  var _pad0: UInt32 = 0
  var fences: UnsafeRawPointer?
}

struct SRBlob {
  var blob_mem: UInt32
  var blob_flags: UInt32
  var blob_id: UInt64
  var size: UInt64
}

let SR_PARAM_USER_DATA: UInt64         = 1
let SR_PARAM_RENDERER_FLAGS: UInt64    = 2
let SR_PARAM_FENCE_CALLBACK: UInt64    = 3
let SR_PARAM_DEBUG_CALLBACK: UInt64    = 6
let SR_PARAM_RENDERER_FEATURES: UInt64 = 11

let SR_FLAGS_USE_VK: UInt64        = 1 << 5
let SR_FLAG_FENCE: UInt32          = 1
let SR_FLAG_FENCE_RING_IDX: UInt32 = 2

final class GfxstreamLibrary {
  let handle: UnsafeMutableRawPointer
  let path: String

  typealias FnInit = @convention(c) (UnsafeMutableRawPointer, UInt64) -> Int32
  typealias FnTeardown = @convention(c) () -> Void
  typealias FnGetCapset = @convention(c) (UInt32, UnsafeMutablePointer<UInt32>, UnsafeMutablePointer<UInt32>) -> Void
  typealias FnFillCaps = @convention(c) (UInt32, UInt32, UnsafeMutableRawPointer) -> Void
  typealias FnCtxCreate = @convention(c) (UInt32, UInt32, UnsafePointer<CChar>, UInt32) -> Int32
  typealias FnCtxDestroy = @convention(c) (UInt32) -> Void
  typealias FnCtxAttach = @convention(c) (Int32, Int32) -> Void
  typealias FnCtxDetach = @convention(c) (Int32, Int32) -> Void
  typealias FnSubmitCmd = @convention(c) (UnsafeMutableRawPointer) -> Int32
  typealias FnCreateBlob = @convention(c) (UInt32, UInt32, UnsafeRawPointer, UnsafePointer<iovec>?, UInt32, UnsafeRawPointer?) -> Int32
  typealias FnResourceMap = @convention(c) (UInt32, UnsafeMutablePointer<UnsafeMutableRawPointer?>, UnsafeMutablePointer<UInt64>) -> Int32
  typealias FnResourceUnmap = @convention(c) (UInt32) -> Int32
  typealias FnResourceMapInfo = @convention(c) (UInt32, UnsafeMutablePointer<UInt32>) -> Int32
  typealias FnResourceUnref = @convention(c) (UInt32) -> Void
  typealias FnAttachIov = @convention(c) (Int32, UnsafeMutablePointer<iovec>?, Int32) -> Int32
  typealias FnDetachIov = @convention(c) (Int32, UnsafeMutablePointer<UnsafeMutablePointer<iovec>?>?, UnsafeMutablePointer<Int32>?) -> Void
  typealias FnCreateFence = @convention(c) (UnsafeRawPointer) -> Int32
  typealias FnSuspend = @convention(c) () -> Int32
  typealias FnSnapshot = @convention(c) (UnsafePointer<CChar>) -> Int32
  typealias FnRestore = @convention(c) (UnsafePointer<CChar>) -> Int32
  typealias FnResume = @convention(c) () -> Int32

  let fnInit: FnInit
  let fnTeardown: FnTeardown?
  let fnGetCapset: FnGetCapset
  let fnFillCaps: FnFillCaps
  let fnCtxCreate: FnCtxCreate
  let fnCtxDestroy: FnCtxDestroy
  let fnCtxAttach: FnCtxAttach
  let fnCtxDetach: FnCtxDetach
  let fnSubmitCmd: FnSubmitCmd
  let fnCreateBlob: FnCreateBlob
  let fnResourceMap: FnResourceMap
  let fnResourceUnmap: FnResourceUnmap
  let fnResourceMapInfo: FnResourceMapInfo?
  let fnResourceUnref: FnResourceUnref
  let fnAttachIov: FnAttachIov?
  let fnDetachIov: FnDetachIov?
  let fnCreateFence: FnCreateFence
  let fnSuspend: FnSuspend?
  let fnSnapshot: FnSnapshot?
  let fnRestore: FnRestore?
  let fnResume: FnResume?

  init?(paths: [String]) {
    var opened: UnsafeMutableRawPointer? = nil
    var chosen = ""
    for p in paths {
      if let h = dlopen(p, RTLD_NOW | RTLD_LOCAL) {
        opened = h
        chosen = p
        break
      }
    }
    guard let h = opened else { return nil }
    self.handle = h
    self.path = chosen

    func sym<T>(_ name: String) -> T? {
      guard let p = dlsym(h, name) else { return nil }
      return unsafeBitCast(p, to: T.self)
    }

    guard
      let fInit: FnInit = sym("stream_renderer_init"),
      let fCap: FnGetCapset = sym("stream_renderer_get_cap_set"),
      let fFill: FnFillCaps = sym("stream_renderer_fill_caps"),
      let fCtxC: FnCtxCreate = sym("stream_renderer_context_create"),
      let fCtxD: FnCtxDestroy = sym("stream_renderer_context_destroy"),
      let fAtt: FnCtxAttach = sym("stream_renderer_ctx_attach_resource"),
      let fDet: FnCtxDetach = sym("stream_renderer_ctx_detach_resource"),
      let fSub: FnSubmitCmd = sym("stream_renderer_submit_cmd"),
      let fBlob: FnCreateBlob = sym("stream_renderer_create_blob"),
      let fMap: FnResourceMap = sym("stream_renderer_resource_map"),
      let fUnmap: FnResourceUnmap = sym("stream_renderer_resource_unmap"),
      let fUnref: FnResourceUnref = sym("stream_renderer_resource_unref"),
      let fFence: FnCreateFence = sym("stream_renderer_create_fence")
    else {
      dlclose(h)
      return nil
    }
    self.fnInit = fInit
    self.fnTeardown = sym("stream_renderer_teardown")
    self.fnGetCapset = fCap
    self.fnFillCaps = fFill
    self.fnCtxCreate = fCtxC
    self.fnCtxDestroy = fCtxD
    self.fnCtxAttach = fAtt
    self.fnCtxDetach = fDet
    self.fnSubmitCmd = fSub
    self.fnCreateBlob = fBlob
    self.fnResourceMap = fMap
    self.fnResourceUnmap = fUnmap
    self.fnResourceMapInfo = sym("stream_renderer_resource_map_info")
    self.fnResourceUnref = fUnref
    self.fnAttachIov = sym("stream_renderer_resource_attach_iov")
    self.fnDetachIov = sym("stream_renderer_resource_detach_iov")
    self.fnCreateFence = fFence
    self.fnSuspend = sym("stream_renderer_suspend")
    self.fnSnapshot = sym("stream_renderer_snapshot")
    self.fnRestore = sym("stream_renderer_restore")
    self.fnResume = sym("stream_renderer_resume")
  }
}
