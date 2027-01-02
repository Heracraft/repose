#!/usr/bin/env python3
"""gfxpatch.py IN OUT : patch the sequence wait of pinned host libgfxstream_backend.dylib
(dockless v0.6.2, sha256 6b6bd681..., DECISIONS I-3044).

VkDecoder::Impl::decode runs every guest Vulkan call in one global order. A call gives up its place only after the
host driver returns, so one long pipeline compile stops every other guest thread, and the waiting threads busy-spin.
The patch adds three small stubs in the unused header padding. Each calls a function pointer from a table in unused
__DATA space (HOOKS); a null pointer keeps the original behaviour, so the patched library alone changes nothing.

  HOOKS+0   uint64 (*pre)(seqnoPtr)                called right before vkCreate{Graphics,Compute}Pipelines runs,
                                                   returns 1 when it already advanced the sequence
  HOOKS+8   uint64 (*wait)(seqnoPtr, want, stop, opcode, decoder)   called once when a packet has to wait for its turn.
                                                   0: it is this packet's turn. 1: run it now, out of order. The hook then
                                                   has set the decoder's sequence flag (+0x238) to 2, so that the end of the
                                                   call does not advance the sequence, and has noted the number for others to skip.
"""
import hashlib
import struct
import sys

if len(sys.argv) != 3:
    sys.exit("usage: gfxpatch.py IN OUT")

SHA = "6b6bd681d190c0fab8f23cc0db506293b87928baacd69092cce4d725a797f75d"
CAVE, HOOKS = 0x3000, 0x72fc00          # __TEXT file offset == vmaddr (segment starts at 0)
GFX_CALL, GFX_FN, GFX_TAIL = 0x2173e8, 0x2383d4, 0x2174dc
CS_CALL, CS_FN, CS_TAIL = 0x2104b0, 0x238588, 0x2105a4
TAIL_INC, TAIL_NOINC = 0x2261f8, 0x226a44
WAIT = 0x203684                          # ldr x8,[sp,#0xb8], head of the spin loop
TURN = 0x2036b4                          # first instruction after the spin loop
PARSE = 0x2035d4                         # ldrb w8,[x20,#0x238], start of the sequence check of the next packet

with open(sys.argv[1], "rb") as f:
    d = bytearray(f.read())
if hashlib.sha256(d).hexdigest() != SHA:
    sys.exit("unexpected input library")
rd = lambda a: struct.unpack_from("<I", d, a)[0]
def wr(a, w): struct.pack_into("<I", d, a, w & 0xffffffff)
def rel(pc, t, bits):
    o = (t - pc) >> 2
    assert -(1 << (bits - 1)) <= o < (1 << (bits - 1)); return o & ((1 << bits) - 1)
b = lambda pc, t: 0x14000000 | rel(pc, t, 26)
bl = lambda pc, t: 0x94000000 | rel(pc, t, 26)
cbz = lambda pc, t, r: 0xB4000000 | rel(pc, t, 19) << 5 | r
def adrp(pc, t, r):
    i = ((t >> 12) - (pc >> 12)) & 0x1fffff; return 0x90000000 | (i & 3) << 29 | (i >> 2) << 5 | r
ldr = lambda r, n, o: 0xF9400000 | (o // 8) << 10 | n << 5 | r
ldrb = lambda r, n, o: 0x39400000 | o << 10 | n << 5 | r
strb = lambda r, n, o: 0x39000000 | o << 10 | n << 5 | r
stp = lambda a, c, n, o: 0xA9000000 | ((o // 8) & 0x7f) << 15 | c << 10 | n << 5 | a
stp_pre = lambda a, c, n, o: 0xA9800000 | ((o // 8) & 0x7f) << 15 | c << 10 | n << 5 | a
ldp = lambda a, c, n, o: 0xA9400000 | ((o // 8) & 0x7f) << 15 | c << 10 | n << 5 | a
ldp_post = lambda a, c, n, o: 0xA8C00000 | ((o // 8) & 0x7f) << 15 | c << 10 | n << 5 | a
mov = lambda a, m: 0xAA0003E0 | m << 16 | a
movw = lambda a, m: 0x2A0003E0 | m << 16 | a
movz = lambda a, i: 0xD2800000 | i << 5 | a
blr = lambda n: 0xD63F0000 | n << 5
SP, XZR = 31, 31

# the sites must hold exactly the instructions this was written against
assert rd(GFX_CALL) == bl(GFX_CALL, GFX_FN) and rd(CS_CALL) == bl(CS_CALL, CS_FN)
assert rd(GFX_TAIL) == b(GFX_TAIL, TAIL_INC) and rd(CS_TAIL) == b(CS_TAIL, TAIL_INC)
assert rd(WAIT) == ldr(8, SP, 0xb8) and rd(TURN) == 0xB9023296 and rd(PARSE) == ldrb(8, 20, 0x238) and not any(d[CAVE:0x3700])

pc = CAVE
d[pc:pc + 16] = b"REPOSE-GFXSEQ-2\0"; pc += 16

def emit(words):
    global pc
    for w in words: wr(pc, w(pc) if callable(w) else w); pc += 4

def call_stub(fn):
    """x28 = 1 when the hook advanced the sequence. Argument registers and the stacked argument reach fn unchanged."""
    global pc
    start = pc
    orig = start + 4 * 18
    emit([movz(28, 0),
          ldrb(16, 20, 0x238), lambda p: cbz(p, orig, 16),          # sequence numbers in use at all?
          lambda p: adrp(p, HOOKS, 16), ldr(16, 16, HOOKS & 0xfff), lambda p: cbz(p, orig, 16),
          stp_pre(0, 1, SP, -0x50), stp(2, 3, SP, 0x10), stp(4, 5, SP, 0x20), stp(6, 7, SP, 0x30), stp(30, XZR, SP, 0x40),
          ldr(0, SP, 0x50 + 0xc8), blr(16), mov(28, 0),
          ldp(2, 3, SP, 0x10), ldp(4, 5, SP, 0x20), ldp(6, 7, SP, 0x30), lambda p: b(p, orig + 4)])
    assert pc == orig
    emit([lambda p: b(p, fn),                                       # no hook: straight to the driver call
          ldp(30, XZR, SP, 0x40), ldp_post(0, 1, SP, 0x50), lambda p: b(p, fn)])
    return start

gfx, cs = call_stub(GFX_FN), call_stub(CS_FN)
tail = pc
emit([lambda p: cbz(p, p + 8, 28), lambda p: b(p, TAIL_NOINC), lambda p: b(p, TAIL_INC)])
wait = pc
emit([lambda p: adrp(p, HOOKS + 8, 16), ldr(16, 16, (HOOKS + 8) & 0xfff), lambda p: cbz(p, p + 36, 16),
      ldr(0, SP, 0xc8), movw(1, 22), ldr(2, SP, 0xb8), movw(3, 21), mov(4, 20), blr(16),
      lambda p: cbz(p, p + 8, 0), lambda p: b(p, TURN),
      ldr(8, SP, 0xb8), lambda p: b(p, WAIT + 4)])
parse = pc                                                          # a packet that ran out of order left 2 in the flag
emit([ldrb(8, 20, 0x238), lambda p: cbz(p, p + 12, 8), movz(8, 1), strb(8, 20, 0x238), lambda p: b(p, PARSE + 4)])
# cbz above must land on the original load
assert pc <= 0x3700

wr(GFX_CALL, bl(GFX_CALL, gfx)); wr(CS_CALL, bl(CS_CALL, cs))
wr(GFX_TAIL, b(GFX_TAIL, tail)); wr(CS_TAIL, b(CS_TAIL, tail)); wr(WAIT, b(WAIT, wait)); wr(PARSE, b(PARSE, parse))
with open(sys.argv[2], "wb") as f:
    f.write(d)
print("gfx stub %#x, compute stub %#x, tail %#x, wait %#x, parse %#x, end %#x" % (gfx, cs, tail, wait, parse, pc))
