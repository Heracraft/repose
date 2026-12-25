// Package metrics defines the repose_api_* families from
// docs/workstreams/10-observability.md §5 and 05-control-plane-api.md
// §5.15. Labels are bounded enums only; project and guest ids never
// appear as labels.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// M holds every api metric.
type M struct {
	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	Hosts           *prometheus.GaugeVec
	// HostState is the same hosts table by identity: 1 for the state each
	// host row is in and 0 for its other states (I-786). Hosts counts
	// states and names no host, so an alert on it can say how many are
	// wrong and never which, and nothing the api knows could be compared
	// with the scrape targets a human copies to the monitoring server.
	// Both of the host alerts that must not depend on that file read this:
	// HostUnreachable (now per host, which is what lets its inhibition be
	// scoped with `equal: [host_id]`) and HostUnregistered (a host row the
	// api created that nothing ever registered -- host-02 sat in that
	// state for 17 hours with no series anywhere and no alert).
	HostState *prometheus.GaugeVec
	// OwnedHosts counts the hosts users own, by state (DECISIONS
	// I-1366). Apart from Hosts and HostState, which describe the fleet
	// repose is on call for: the host alerts read those, and a user's Mac
	// mini switched off at night is not an incident the owner can act on.
	// Nothing alerts on this one; it is the number that says how many
	// machines joined from outside.
	OwnedHosts *prometheus.GaugeVec
	// OwnedHostsByHostdVersion counts owned hosts by the hostd version
	// their last Hello named (DECISIONS I-2065): the rollout's progress,
	// which `repose-admin rollout show` also prints. A version a host
	// stopped running drops out at the next refresh.
	OwnedHostsByHostdVersion *prometheus.GaugeVec
	// HostdUpdatesRefusedTotal counts the installs an owned host's
	// updater refused, by result: rolled_back (the new hostd did not
	// reconnect) or selftest_failed (DECISIONS I-2063). The
	// HostdUpdateRefused alert reads it.
	HostdUpdatesRefusedTotal *prometheus.CounterVec
	// LayerHaltsTotal counts core layer releases that halted themselves
	// after two accounts' machines went back (DECISIONS I-2689). LayerGuests
	// is running machines by where they are: on_target, behind, failed.
	LayerHaltsTotal prometheus.Counter
	LayerGuests     *prometheus.GaugeVec
	Projects        *prometheus.GaugeVec
	ScheduleTotal   *prometheus.CounterVec
	// RestingWakeTotal counts the wakes the api asked for, by reason and
	// result (DECISIONS I-818, I-822). `result` is `woken` (the machine
	// was frozen and came back), `awake` (nothing to do) or `failed`.
	// hostd's own repose_host_guest_wake_failed_total cannot see the
	// failures where hostd never answered at all -- a host that is not
	// connected, or a wake that ran out of time -- and those are exactly
	// the ones a user feels as a dial that did not come back.
	RestingWakeTotal *prometheus.CounterVec
	// RestingCandidates is how many machines the rest rule picked at the
	// last tick (DECISIONS I-844): `result="paused"` were sent a pause,
	// `result="would_rest"` is the dry run -- the rule's own judgement on
	// machines whose host does not take pauses, which nothing will touch.
	RestingCandidates *prometheus.GaugeVec
	// BrowserViewsTotal counts the dashboard's browser-view streams by
	// the outcome they closed with (DECISIONS I-1216). By result only:
	// this registry refuses a project_id label at registration, so the
	// per-project figures stay in the two log lines.
	BrowserViewsTotal *prometheus.CounterVec
	// RestingCandidateMinutesTotal adds each tick's candidates, so the
	// counter integrates into the machine-hours a fleet would have
	// rested. That figure is what the proposal estimated from three
	// accounts at 29 to 48 percent of running time and what nothing has
	// measured since; a week of this says it for the real fleet before a
	// single machine is frozen.
	RestingCandidateMinutesTotal *prometheus.CounterVec
	CertsIssuedTotal             prometheus.Counter
	CertsRevokedTotal            prometheus.Counter
	RollupLagSeconds             prometheus.Gauge
	RollupDuration               prometheus.Histogram
	NotifyTotal                  *prometheus.CounterVec
	NotifyDeliveryLatencySeconds prometheus.Histogram
	OutboxDepth                  prometheus.Gauge
	OutboxLagSeconds             prometheus.Gauge
	// TriggerRuns counts every run the api records, by the door it came
	// in (`kind`: route, clock or hand) and how it ended, and
	// TriggerRunSeconds is how long a finished run took (DECISIONS
	// I-1256). The label is `kind` and not `source` because the obs
	// rules keep a fixed low-cardinality list and `source` is not on
	// it. A trigger's name is not a label either: it is the user's own
	// word, and a value outside a fixed set is a new series per value
	// (I-445).
	TriggerRuns       *prometheus.CounterVec
	TriggerRunSeconds prometheus.Histogram
	// BillingWebhookTotal counts Polar webhook deliveries by event kind and
	// result; BillingWebhookRejected reads the bad_signature series.
	BillingWebhookTotal *prometheus.CounterVec
	// BillingOverageChargesTotal counts egress overage lines sent to Polar
	// by result; OverageChargeFailed reads the error series.
	BillingOverageChargesTotal *prometheus.CounterVec
	// BillingGateRefusedTotal counts payment_required refusals by reason
	// and by the plan the account was on, "none" without one (I-802). The
	// plan separates a refusal that is an upgrade worth $40 a month from
	// one that says the entry seat is too small for the work: a
	// plan_limit on Solo is the first, a run of them across every plan is
	// the second.
	BillingGateRefusedTotal *prometheus.CounterVec
	// BillingSubscriptions counts subscription webhooks by plan and status,
	// which is the dashboard's view of the plan mix.
	BillingSubscriptions *prometheus.CounterVec
	// BillingStopsTotal counts machines the api stopped for billing, by
	// reason (past_due, ended, egress); BillingStopped alerts on it.
	BillingStopsTotal *prometheus.CounterVec
	// BillingCheckoutFailedTotal counts checkouts Polar failed to create
	// (DECISIONS I-1928); CheckoutFailing reads it.
	BillingCheckoutFailedTotal prometheus.Counter
	SnapshotAgeSeconds         prometheus.Gauge
	GRPCStreams                prometheus.Gauge
	OpsTotal                   *prometheus.CounterVec
	OpsOpen                    *prometheus.GaugeVec
	BuildDuration              *prometheus.HistogramVec
	SecretsOpsTotal            *prometheus.CounterVec
	CommandsTotal              *prometheus.CounterVec
	SamplesTotal               prometheus.Counter
	EventsTotal                *prometheus.CounterVec
	HostWarningsTotal          *prometheus.CounterVec
	// HostReportsRefused counts what a host reported that the api dropped
	// (I-445..I-447): foreign_guest (a guest of a project placed on
	// another host, or on none), project_cap (a project past its hourly
	// cap on stored guest events), bad_snapshot (a snapshot path outside
	// the project's prefix).
	HostReportsRefused *prometheus.CounterVec
	// SamplesFailed counts guests whose sample row was not stored as sent:
	// guest_fields (stored with the host-measured fields only), insert
	// (nothing stored).
	SamplesFailed       *prometheus.CounterVec
	EgressAlertProjects prometheus.Gauge
	// PartitionDropFailTotal is the input of the PartitionDropFail alert
	// (ops/alerts.yaml): the sample tables keep partitions past retention, so
	// Postgres grows and nothing else breaks.
	PartitionDropFailTotal prometheus.Counter
	BillingGapMinutes      prometheus.Counter
	KeyVaultErrorsTotal    prometheus.Counter
	// AbuseStopsTotal counts guests the api stopped by itself, by kind
	// (miner: DECISIONS I-239); MinerStopped alerts on any increase.
	AbuseStopsTotal *prometheus.CounterVec
	// AbuseHeldProjects is the projects whose start is refused until an
	// operator runs `repose-admin abuse clear`.
	AbuseHeldProjects prometheus.Gauge
	// AbuseListBadLines is how many ABUSE_LIST lines the api left out at
	// start (I-1826); AbuseListBadLines alerts on any.
	AbuseListBadLines prometheus.Gauge
	// AbuseBusyUnattendedProjects is the BusyUnattended alert's input:
	// projects at full CPU on every vCPU for six hours with no session, no
	// tmux client and no agent (I-239), recomputed from meter_samples.
	AbuseBusyUnattendedProjects prometheus.Gauge
	// SeatsTotal and SeatsHeld are the fleet's seats (DECISIONS I-290,
	// I-739): what the ready hosts deliver, each the smaller of its
	// memory and its cores (or SEATS_TOTAL), and those held by live
	// subscriptions and unexpired invitations.
	SeatsTotal prometheus.Gauge
	SeatsHeld  prometheus.Gauge
	// SnapshotExpiryFailTotal counts expired snapshots the sweep could not
	// delete, by reason (DECISIONS I-800). The sweep logs each and goes on
	// so one bad blob does not stop the rest (I-130), which also means a
	// blob store that refuses every delete is visible only in the log.
	SnapshotExpiryFailTotal *prometheus.CounterVec
	// BlobConfigured is 1 when the api has a real blob store and 0 when it
	// is the mark-only stand-in (I-800). With 0 the retention marks rows
	// deleted in Postgres and deletes no bytes, so a mistyped storage
	// variable on a redeploy turns off every delete silently and the only
	// bound left is the container's own lifecycle rule.
	BlobConfigured prometheus.Gauge
	// Subscriptions is the live subscriptions by plan and status, and
	// MRRCents the plan revenue a month they stand for, at the list price
	// each one is on and with the founding discount taken off while it
	// runs (DECISIONS I-802). Every plan and status pair is published,
	// zero included, so a ratio over them reads zero instead of going
	// blank. Both are set from the minute tick on every replica.
	//
	// MRRCents is right only while one list price per plan is live: no
	// price is stored per subscription, so a subscription that keeps an
	// older price after a price change (PRICING.md "Changing prices")
	// would be counted at today's. The same gap is why the api cannot yet
	// hold a price for 12 months; see proposals/2026-10-11-price-level.md
	// §6.
	Subscriptions *prometheus.GaugeVec
	MRRCents      *prometheus.GaugeVec
	// WaitlistWaiting is the users holding a place on the seats waitlist
	// (DECISIONS I-269, I-290), set by the invite tick; a queue that
	// grows is a host to add (RUNBOOK "Waitlist growing").
	WaitlistWaiting prometheus.Gauge
	// WaitlistJoinedTotal counts users put on the waitlist by a refused
	// checkout or POST /billing/waitlist; WaitlistInvitedTotal the
	// invitations the tick sent, WaitlistConvertedTotal the invited users
	// whose subscription arrived, WaitlistExpiredTotal the holds that ran
	// out.
	WaitlistJoinedTotal    prometheus.Counter
	WaitlistInvitedTotal   prometheus.Counter
	WaitlistConvertedTotal prometheus.Counter
	WaitlistExpiredTotal   prometheus.Counter
	// GuestResumesPending is the machines a host restart stopped that the
	// api has not yet started or closed (DECISIONS I-645): above 0 for
	// 20 minutes pages (ResumeStalled). GuestResumesTotal counts the rows
	// decided, by outcome (the result label).
	GuestResumesPending prometheus.Gauge
	GuestResumesTotal   *prometheus.CounterVec
}

// New registers every family on reg.
func New(reg prometheus.Registerer) *M {
	m := &M{
		RequestsTotal:                prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_requests_total", Help: "HTTP requests by route, method and status."}, []string{"route", "method", "status"}),
		RequestDuration:              prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repose_api_request_duration_seconds", Help: "HTTP request latency by route.", Buckets: prometheus.DefBuckets}, []string{"route"}),
		Hosts:                        prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_hosts", Help: "Hosts by state."}, []string{"state"}),
		HostState:                    prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_host_state", Help: "1 for the state each host row is in, 0 for its other states (I-786)."}, []string{"host_id", "state"}),
		OwnedHostsByHostdVersion:     prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_owned_hosts_by_hostd_version", Help: "Owned hosts by the hostd version their last Hello named (I-2065)."}, []string{"version"}),
		HostdUpdatesRefusedTotal:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_hostd_updates_refused_total", Help: "hostd installs an owned host's updater refused, by result: rolled_back, selftest_failed (I-2063)."}, []string{"result"}),
		LayerHaltsTotal:              prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_layer_halts_total", Help: "Core layer releases that halted themselves (I-2689)."}),
		LayerGuests:                  prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_layer_guests", Help: "Running machines by their core layer: on_target, behind, failed (I-2689)."}, []string{"state"}),
		OwnedHosts:                   prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_owned_hosts", Help: "Hosts users own, by state (I-1366); the fleet's own are in repose_api_hosts."}, []string{"state"}),
		Projects:                     prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_projects", Help: "Projects by state and class."}, []string{"state", "class"}),
		ScheduleTotal:                prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_schedule_total", Help: "Placement attempts by result."}, []string{"result"}),
		RestingWakeTotal:             prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_resting_wake_total", Help: "Wakes of a frozen machine the api asked for, by reason and result: woken, awake, failed (I-818)."}, []string{"reason", "result"}),
		RestingCandidates:            prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_resting_candidates", Help: "Machines the rest rule picked at the last tick, by result: paused, would_rest (I-844)."}, []string{"result"}),
		RestingCandidateMinutesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_resting_candidate_minutes_total", Help: "Candidate-minutes the rest rule picked, by result: integrates into the machine-hours a fleet would rest (I-844)."}, []string{"result"}),
		BrowserViewsTotal:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_browser_views_total", Help: "Browser-view streams by the outcome they closed with: closed, idle, cap, budget, too_large, error, refused (I-1216)."}, []string{"result"}),
		CertsIssuedTotal:             prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_certs_issued_total", Help: "User certificates issued."}),
		CertsRevokedTotal:            prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_certs_revoked_total", Help: "Certificates revoked."}),
		RollupLagSeconds:             prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_rollup_lag_seconds", Help: "Age of the newest rolled-up hour."}),
		RollupDuration:               prometheus.NewHistogram(prometheus.HistogramOpts{Name: "repose_api_rollup_duration_seconds", Help: "Hourly rollup duration.", Buckets: prometheus.ExponentialBuckets(0.01, 4, 8)}),
		NotifyTotal:                  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_notify_total", Help: "Notification deliveries by channel and result."}, []string{"channel", "result"}),
		NotifyDeliveryLatencySeconds: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "repose_api_notify_delivery_latency_seconds", Help: "Event timestamp to delivered timestamp, successful deliveries only.", Buckets: prometheus.ExponentialBuckets(1, 2, 12)}),
		OutboxDepth:                  prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_outbox_depth", Help: "Undelivered outbox rows."}),
		OutboxLagSeconds:             prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_outbox_lag_seconds", Help: "How long the oldest due outbox row has waited past its next_at."}),
		TriggerRuns:                  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_trigger_runs_total", Help: "Trigger runs the api recorded, by the door they came in (route, clock, hand) and how they ended."}, []string{"kind", "state"}),
		TriggerRunSeconds:            prometheus.NewHistogram(prometheus.HistogramOpts{Name: "repose_trigger_run_seconds", Help: "How long a finished trigger run took.", Buckets: []float64{1, 5, 15, 60, 300, 900, 3600, 14400}}),
		BillingWebhookTotal:          prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_billing_webhook_total", Help: "Polar webhook deliveries by event kind and result."}, []string{"kind", "result"}),
		BillingOverageChargesTotal:   prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_billing_overage_charges_total", Help: "Egress overage lines sent to Polar by result."}, []string{"result"}),
		BillingGateRefusedTotal:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_billing_gate_refused_total", Help: "Compute refused with payment_required, by reason and plan."}, []string{"reason", "plan"}),
		BillingSubscriptions:         prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_billing_subscriptions_total", Help: "Subscription webhooks applied, by plan and status."}, []string{"plan", "status"}),
		SnapshotExpiryFailTotal:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_snapshot_expiry_fail_total", Help: "Expired snapshots the sweep could not delete, by reason."}, []string{"reason"}),
		BlobConfigured:               prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_blob_configured", Help: "1 when a real blob store is configured, 0 for the mark-only stand-in."}),
		Subscriptions:                prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_subscriptions", Help: "Live subscriptions by plan and status."}, []string{"plan", "status"}),
		MRRCents:                     prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_mrr_cents", Help: "Plan revenue a month in cents by status, at the list price each subscription is on."}, []string{"status"}),
		BillingStopsTotal:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_billing_stops_total", Help: "Machines the api stopped for billing, by reason."}, []string{"reason"}),
		BillingCheckoutFailedTotal:   prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_billing_checkout_failed_total", Help: "Checkouts Polar failed to create (I-1928)."}),
		SnapshotAgeSeconds:           prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_snapshot_age_seconds", Help: "Over running projects, the longest time since the later of the newest snapshot and the last start."}),
		GRPCStreams:                  prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_grpc_streams", Help: "Connected host streams."}),
		OpsTotal:                     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_ops_total", Help: "Ops finished by kind and state."}, []string{"kind", "state"}),
		OpsOpen:                      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "repose_api_ops_open", Help: "Ops pending or running by kind."}, []string{"kind"}),
		BuildDuration:                prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repose_api_build_duration_seconds", Help: "Build op duration by result.", Buckets: prometheus.ExponentialBuckets(1, 2, 12)}, []string{"result"}),
		SecretsOpsTotal:              prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_secrets_ops_total", Help: "Secret operations by op."}, []string{"op"}),
		CommandsTotal:                prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_commands_total", Help: "hostd commands by kind and result."}, []string{"kind", "result"}),
		SamplesTotal:                 prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_samples_total", Help: "Sample messages ingested."}),
		EventsTotal:                  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_events_total", Help: "Events ingested by kind."}, []string{"kind"}),
		HostWarningsTotal:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_host_warnings_total", Help: "Host warnings by kind."}, []string{"kind"}),
		HostReportsRefused:           prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_host_reports_refused_total", Help: "Host events, Hello entries and samples the api dropped, by reason."}, []string{"reason"}),
		SamplesFailed:                prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_samples_failed_total", Help: "Guests whose sample row was not stored as sent, by reason."}, []string{"reason"}),
		PartitionDropFailTotal:       prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_partition_drop_fail_total", Help: "Partition maintenance runs that failed (docs/workstreams/10-observability.md §6)."}),
		EgressAlertProjects:          prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_egress_alert_projects", Help: "Projects over 1 TB egress in 24 h."}),
		BillingGapMinutes:            prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_billing_gap_minutes_total", Help: "Minutes a running project had no sample."}),
		KeyVaultErrorsTotal:          prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_keyvault_errors_total", Help: "Key Vault failures."}),
		AbuseStopsTotal:              prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_abuse_stops_total", Help: "Guests the api stopped for abuse, by kind."}, []string{"kind"}),
		AbuseListBadLines:            prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_abuse_list_bad_lines", Help: "ABUSE_LIST lines left out at start because they are not an entry."}),
		AbuseHeldProjects:            prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_abuse_held_projects", Help: "Projects whose start is refused until repose-admin abuse clear."}),
		AbuseBusyUnattendedProjects:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_abuse_busy_unattended_projects", Help: "Projects at full CPU on every vCPU for 6 h with no session, tmux client or agent."}),
		SeatsTotal:                   prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_seats_total", Help: "Seats on the fleet: per ready host the smaller of its 8 GB memory blocks and what its cores can serve, or SEATS_TOTAL."}),
		SeatsHeld:                    prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_seats_held", Help: "Seats held by live subscriptions and unexpired waitlist invitations."}),
		WaitlistWaiting:              prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_waitlist_waiting", Help: "Users waiting on the seats waitlist."}),
		WaitlistJoinedTotal:          prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_waitlist_joined_total", Help: "Users put on the seats waitlist."}),
		WaitlistInvitedTotal:         prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_waitlist_invited_total", Help: "Waitlist invitations the api sent."}),
		WaitlistConvertedTotal:       prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_waitlist_converted_total", Help: "Invited users whose subscription arrived."}),
		WaitlistExpiredTotal:         prometheus.NewCounter(prometheus.CounterOpts{Name: "repose_api_waitlist_expired_total", Help: "Waitlist invitations whose 72-hour hold ran out."}),
		GuestResumesPending:          prometheus.NewGauge(prometheus.GaugeOpts{Name: "repose_api_guest_resumes_pending", Help: "Machines a host restart stopped that the api has not started or closed yet (I-645)."}),
		GuestResumesTotal:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repose_api_guest_resumes_total", Help: "Resume rows decided, by outcome (I-645)."}, []string{"result"}),
	}
	// The alert on stops reads increase(); a series that exists from start
	// is what lets the first stop register as one.
	m.AbuseStopsTotal.WithLabelValues("miner")
	m.AbuseStopsTotal.WithLabelValues("trial_cpu")
	for _, r := range []string{"past_due", "ended", "egress"} {
		m.BillingStopsTotal.WithLabelValues(r)
	}
	m.BillingWebhookTotal.WithLabelValues("none", "bad_signature")
	m.BillingOverageChargesTotal.WithLabelValues("ok")
	m.BillingOverageChargesTotal.WithLabelValues("error")
	for _, r := range RefusedReasons {
		m.HostReportsRefused.WithLabelValues(r)
	}
	for _, r := range []string{"guest_fields", "insert"} {
		m.SamplesFailed.WithLabelValues(r)
	}
	for _, o := range BrowserViewOutcomes {
		m.BrowserViewsTotal.WithLabelValues(o)
	}
	reg.MustRegister(m.AbuseListBadLines, m.RequestsTotal, m.RequestDuration, m.Hosts, m.HostState, m.Projects, m.ScheduleTotal, m.CertsIssuedTotal, m.CertsRevokedTotal,
		m.RollupLagSeconds, m.RollupDuration, m.NotifyTotal, m.NotifyDeliveryLatencySeconds, m.OutboxDepth, m.OutboxLagSeconds, m.TriggerRuns, m.TriggerRunSeconds, m.BillingWebhookTotal, m.BillingOverageChargesTotal, m.BillingGateRefusedTotal, m.BillingSubscriptions, m.Subscriptions, m.MRRCents, m.BillingStopsTotal, m.BillingCheckoutFailedTotal, m.SnapshotAgeSeconds,
		m.SnapshotExpiryFailTotal, m.BlobConfigured,
		m.GRPCStreams, m.OpsTotal, m.OpsOpen, m.BuildDuration, m.SecretsOpsTotal, m.CommandsTotal, m.SamplesTotal, m.EventsTotal,
		m.HostWarningsTotal, m.HostReportsRefused, m.SamplesFailed, m.EgressAlertProjects, m.BillingGapMinutes, m.KeyVaultErrorsTotal,
		m.PartitionDropFailTotal, m.AbuseStopsTotal, m.AbuseHeldProjects, m.AbuseBusyUnattendedProjects,
		m.OwnedHosts, m.OwnedHostsByHostdVersion, m.HostdUpdatesRefusedTotal, m.LayerHaltsTotal, m.LayerGuests, m.SeatsTotal, m.SeatsHeld, m.WaitlistWaiting, m.WaitlistJoinedTotal, m.WaitlistInvitedTotal, m.WaitlistConvertedTotal, m.WaitlistExpiredTotal,
		m.GuestResumesPending, m.GuestResumesTotal, m.RestingWakeTotal,
		m.RestingCandidates, m.RestingCandidateMinutesTotal, m.BrowserViewsTotal)
	return m
}

// BrowserViewOutcomes is the closed set of words a browser-view stream
// ends with, which is both the `result` label of
// repose_api_browser_views_total and the `outcome` field of the
// browser_view_close log line (I-1216). The api refuses any other.
var BrowserViewOutcomes = []string{"closed", "idle", "cap", "budget", "too_large", "error", "refused"}

// RefusedReasons is the reason enum of repose_api_host_reports_refused_total.
var RefusedReasons = []string{"foreign_guest", "project_cap", "bad_snapshot", "foreign_command"}

// NewNop returns metrics on a private registry (tests). It is the checked
// registry of internal/obs/metrics, so a series that breaks the naming rules
// of docs/workstreams/10-observability.md §5 fails a unit test rather than a
// deployment.
func NewNop() *M { return New(obsmetrics.New(obs.ComponentAPI)) }
