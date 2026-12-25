// Package eventverbs is the one word each event kind is said with: the
// notification's title (`todo-app: claude finished`), `repose events`
// and status's last event line (DECISIONS I-634). Before it the two
// tables differed (`finished` on the phone, `done` in the CLI), so a
// search for the word you were sent missed the row.
package eventverbs

import "strings"

// Verbs are the notification titles' words, which the CLI took: they
// are what reaches the phone and the email subject first, and what a
// mail filter matches.
var Verbs = map[string]string{
	"completed":      "finished",
	"needs_input":    "needs input",
	"error":          "hit an error",
	"agent_message":  "says",
	"agent_question": "asks",
	"agent_done":     "is done",
	// `repose say` reached the agent's terminal (DECISIONS I-1144). It
	// notifies nobody, so this word is only ever read in `repose events`
	// and the dashboard's event stream.
	"agent_prompted": "got a message",
	// A trigger's run (DECISIONS I-1256). `trigger_run` is every run
	// that ended and notifies nobody; `trigger_failed` is the one that
	// reaches the owner, and its title names the trigger.
	"trigger_run":          "ran a trigger",
	"trigger_failed":       "trigger failed",
	"idle_running":         "unused for 24h, holding plan memory",
	"temp_expiring":        "destroyed in an hour",
	"temp_destroyed":       "temporary machine destroyed",
	"personal_failed":      "machine.nix did not apply",
	"boot_failed":          "new system did not boot",
	"guest_state_changed":  "machine",
	"notifications_paused": "notifications paused",
	// The server under the machine restarted (DECISIONS I-645): the
	// project event, and the user's notice that names no project.
	"host_restarted":     "server restarted",
	"machines_restarted": "server restarted",
	// A connector's token stopped working (DECISIONS I-1850).
	"connector_broken": "connector broken",
	// A connector's auto-extend gave an agent more time on a grant
	// (DECISIONS I-2050).
	"grant_extended": "grant extended",
	// A connector's auto-read approved a safe read-only narrow grant
	// without waking the owner (DECISIONS I-2344).
	"grant_auto_read": "read grant approved",
	// It did not shut down when asked (DECISIONS I-2717).
	"power_cut": "power cut",
	// A host of the user's own ran out of memory and the kernel stopped
	// this machine (DECISIONS I-1632).
	"oom_stopped": "stopped, host out of memory",
	// The machine ran out of memory and the kernel killed a process in
	// it, at most once an hour (DECISIONS I-1943).
	"oom_killed": "out of memory",
	// A machine whose quick restarts did not help (DECISIONS I-2683).
	"machine_crashed": "keeps crashing",
	// A frozen machine whose memory is kept (DECISIONS I-2733).
	"wake_failed": "did not wake",
	// A host of the user's own whose disk pool filled (DECISIONS I-1992):
	// the machine repose stopped for filling it, a machine that ran while
	// it was full, and the owner's notice before it fills.
	"disk_stopped":   "stopped, host disk nearly full",
	"disk_errors":    "disk errors, host disk full",
	"host_disk_high": "host disk filling up",
	// The machine hangs and only a restart helps (DECISIONS I-2714).
	"console_blocked": "hangs, needs a restart",
	// A host of the user's own stopped answering for five minutes, and
	// answers again (DECISIONS I-2058).
	"host_offline": "host offline",
	"host_back":    "host back online",
	// A running machine whose guestd has not answered for about three
	// minutes (DECISIONS I-1652). It notifies nobody.
	"not_answering": "not answering",
	// A machine resting paused past the freeze line that repose keeps
	// paused, once per rest (DECISIONS I-2022). It notifies nobody.
	"not_frozen": "kept paused",
	// An async freeze op that failed (DECISIONS I-2587).
	"freeze_failed": "freeze failed",
}

// Verb is kind's word, or the kind with its separators as spaces.
func Verb(kind string) string {
	if v, ok := Verbs[kind]; ok {
		return v
	}
	return strings.NewReplacer("_", " ", ".", " ").Replace(kind)
}
