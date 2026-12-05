# agy: plugin hooks

Antigravity CLI 1.5.20 runs the hooks in a plugin's `hooks.json`. The
platform plugin (`/etc/repose/antigravity-plugin`, linked to
`~/.gemini/config/plugins/repose`, I-1760) declares two, both running
`repose-hook --agent agy` (DECISIONS I-1762):

- `PreInvocation` (`pre-invocation.json`): agy is about to call the model.
  It fires before every model call of a turn, with `invocationNum` counted
  from 0 within the turn (`pre-invocation-second-call.json` is the call
  after a tool ran), so only `invocationNum` 0 maps to `prompt`.
  `lastUserInput` is never decoded.
- `Stop` (`stop.json`): the execution loop ended. With `fullyIdle` true it
  maps to `completed`; the summary is the last `PLANNER_RESPONSE` step with
  text in `transcriptPath` (`transcript_full.jsonl` is that file from the
  same run), else "agy finished". `fullyIdle` false (a background task
  still runs) is no event (`stop-background-running.json`).
- When a background command agy started ends, agy starts another
  execution by itself, its `PreInvocation` again at `invocationNum` 0
  (`pre-invocation-after-background.json`). At that hook the transcript's
  newest step is agy's own (`transcript_background.jsonl`), where a
  user's next turn has its `USER_INPUT` (`pre-invocation-second-turn.json`
  with `transcript_second_turn.jsonl`), so the first maps to `resume`.

`session-start.json`, `post-invocation.json` and `post-tool-use.json` are
the other events of the same runs; repose reports none of them.

Captured 2026-11-29 from the real binary (sha512 as Google's manifest) in a
temp HOME, `agy -p`, with `modelProvider: gemini` and
`GOOGLE_GEMINI_BASE_URL` at a stand-in that answers one text part, or one
`run_command` call and then text. Paths are rewritten to `/home/dev`; no
field was added or removed. The payload names its event in
`hookEventName`, which agy's docs do not list.
