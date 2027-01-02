/*
 * SPDX-License-Identifier: MIT
 *
 * gfxseq.c: hooks for the global sequence wait in host libgfxstream_backend.dylib
 * (DECISIONS I-3044).
 *
 * The guest numbers all Vulkan calls, and host VkDecoder::Impl::decode runs each
 * call only after every lower-numbered call has returned from the host driver.
 * One slow pipeline compile therefore stalls every other guest thread, and waiting
 * threads busy-spin. gfxpatch.py installs a two-pointer hook table in pinned
 * dockless v0.6.2 libgfxstream_backend.dylib; this companion library fills it:
 *
 *   pre   Called right before vkCreate{Graphics,Compute}Pipelines. Advances the
 *         sequence counter immediately so shader compiles run concurrently with
 *         each other and with other guest threads.
 *   wait  Called when a packet is not next. Lets synchronous waits, resets, and
 *         status queries run out of order and replaces busy-spin with ARM64 WFE.
 *
 * repose-vm loads librepose-gfxseq.dylib beside libgfxstream_backend.dylib when
 * present (or via DYLD_INSERT_LIBRARIES). Without it, with REPOSE_GFXSEQ=0, or
 * with an unpatched/source-built libgfxstream_backend.dylib, hooks stay off.
 *
 * Build (macOS arm64):
 *   ops/mac/gfxseq/build.sh OUT_DIR
 */
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define SIGNATURE     "REPOSE-GFXSEQ-2"
#define SIGNATURE_AT  0x3000
#define TABLE_AT      0x72fc00
#define DECODER_FLAG  0x238   /* set to 2: the end of this call must not advance the order */
#define MAX_SKIPPED   512

/* Calls that ran out of order, until the counter has passed their number. Whoever finds the counter right
 * in front of one moves it on. */
static struct {
   _Atomic uint32_t *seq;
   uint32_t number;
   uint32_t seen;   /* the counter when the call came in */
} skipped[MAX_SKIPPED];
static _Atomic int skipped_count;
static pthread_mutex_t skipped_lock = PTHREAD_MUTEX_INITIALIZER;

static uint64_t
before_compile(_Atomic uint32_t *seq)
{
   if (!seq)
      return 0;

   atomic_fetch_add(seq, 1);
   return 1;
}

/* Calls that are synchronous, and that an application may only make once the calls they depend on have
 * returned or their work has completed. A wait that overtakes its own submission is legal. */
static int
runs_out_of_order(uint32_t opcode)
{
   switch (opcode) {
   case 20037:     /* vkResetFences */
   case 20038:     /* vkGetFenceStatus */
   case 20039:     /* vkWaitForFences */
   case 20087:     /* vkResetCommandPool */
   case 224777382: /* vkWaitSemaphores */
   case 263904357: /* vkWaitSemaphoresKHR */
   case 267066974: /* vkGetSemaphoreCounterValue */
      return 1;
   default:
      return 0;
   }
}

/* A guest process can die with a number taken that it never sends, and then its later calls stay in the
 * list. The next process starts to count at 0 and can have its counter at the same address. A counter
 * only grows, so a value below the one an entry has seen shows that the entry is not from this process. */
static int
is_stale(int i, uint32_t now)
{
   return (int32_t)(now - skipped[i].seen) < 0 || (int32_t)(skipped[i].number - now) < 1;
}

static int
counter_can_move(const _Atomic uint32_t *seq, uint32_t now)
{
   int count = atomic_load_explicit(&skipped_count, memory_order_acquire);

   for (int i = 0; i < count; i++) {
      if (skipped[i].seq == seq && (skipped[i].number - now == 1 || is_stale(i, now)))
         return 1;
   }

   return 0;
}

static void
advance_past_skipped(_Atomic uint32_t *seq)
{
   if (!counter_can_move(seq, atomic_load(seq)))
      return;

   pthread_mutex_lock(&skipped_lock);

   for (int i = 0; i < skipped_count;) {
      uint32_t now = atomic_load(seq);

      if (skipped[i].seq == seq && (skipped[i].number - now == 1 || is_stale(i, now))) {
         int due = !is_stale(i, now), last = skipped_count - 1;
         skipped[i] = skipped[last];
         atomic_store(&skipped_count, last);

         if (due)
            atomic_fetch_add(seq, 1);

         i = 0;
      } else {
         i++;
      }
   }

   pthread_mutex_unlock(&skipped_lock);
}

static void
forget_process(const _Atomic uint32_t *seq)
{
   pthread_mutex_lock(&skipped_lock);

   for (int i = skipped_count - 1; i >= 0; i--) {
      if (skipped[i].seq == seq) {
         skipped[i] = skipped[skipped_count - 1];
         atomic_store(&skipped_count, skipped_count - 1);
      }
   }

   pthread_mutex_unlock(&skipped_lock);
}

static uint64_t
wait_for_turn(_Atomic uint32_t *seq, uint32_t number, const volatile uint8_t *stop, uint32_t opcode,
              uint8_t *decoder)
{
   const volatile uint8_t *stop_process = (const volatile uint8_t *)seq + 4;

   if (runs_out_of_order(opcode)) {
      pthread_mutex_lock(&skipped_lock);
      int fits = skipped_count < MAX_SKIPPED;

      if (fits) {
         skipped[skipped_count].seq = seq;
         skipped[skipped_count].number = number;
         skipped[skipped_count].seen = atomic_load(seq);
         atomic_store(&skipped_count, skipped_count + 1);
      }

      pthread_mutex_unlock(&skipped_lock);

      if (fits) {
         decoder[DECODER_FLAG] = 2;
         advance_past_skipped(seq);
         return 1;
      }
   }

   for (;;) {
      advance_past_skipped(seq);

      /* Arm the monitor first and look at the list again after that. Any change of the counter from here
       * on ends the WFE, so neither a turn nor a new entry in front of the counter can be missed. */
      uint32_t now = __builtin_arm_ldaex((uint32_t *)seq);

      if (number - now == 1 || (*stop & 1) || (*stop_process & 1)) {
         __builtin_arm_clrex();

         if (*stop_process & 1)
            forget_process(seq);

         return 0;
      }

      if (!counter_can_move(seq, now))
         __builtin_arm_wfe();
   }
}

static void
image_added(const struct mach_header *header, intptr_t slide)
{
   const char *base = (const char *)header;
   Dl_info info;
   (void)slide;

   if (!header || header->magic != MH_MAGIC_64)
      return;

   if (!dladdr(header, &info) || !info.dli_fname || !strstr(info.dli_fname, "gfxstream_backend"))
      return;

   if (memcmp(base + SIGNATURE_AT, SIGNATURE, sizeof(SIGNATURE))) {
      fprintf(stderr, "event=gpu_gfxseq_skipped reason=unpatched_library\n");
      return;
   }

   void *_Atomic *table = (void *_Atomic *)(base + TABLE_AT);
   atomic_store(&table[1], (void *)wait_for_turn);
   atomic_store(&table[0], (void *)before_compile);
   fprintf(stderr, "event=gpu_gfxseq_enabled\n");
}

__attribute__((constructor)) static void
init(void)
{
   const char *enable = getenv("REPOSE_GFXSEQ");

   if (!enable || strcmp(enable, "0"))
      _dyld_register_func_for_add_image(image_added);
}
