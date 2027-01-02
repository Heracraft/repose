package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	neturl "net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // PATCH /me validates tz without depending on the host's zoneinfo

	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/checkoutname"
	"github.com/heracraft/repose/internal/menu"
	"github.com/heracraft/repose/internal/multiplexer"
)

var (
	nameRe       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	secretNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	slugStripRe  = regexp.MustCompile(`[^a-z0-9-]+`)
	slugRunRe    = regexp.MustCompile(`-+`)
)

const (
	maxFragmentBytes = 256 << 10
	maxSecretBytes   = 64 << 10
	retentionDays    = 30

	// forceEvalErrorMarker in a fragment makes putConfig answer the exact
	// first canonical eval_failed message from nix-build-contract.md
	// instead of applying, so a consumer can test the error path without a
	// real Nix evaluation.
	forceEvalErrorMarker = "repose-force-eval-error"
)

var reservedSecretNames = map[string]bool{
	"ssh_host_ed25519_key":          true,
	"ssh_host_ed25519_key-cert.pub": true,
	"user_ca.pub":                   true,
}

var classes = map[string]int64{
	"tiny":  10 << 30,
	"small": 20 << 30,
	"large": 40 << 30,
	"xl":    80 << 30,
}

// A fifth entry would be a class the api does not have; scheduler.DefaultVolume
// is the real table and TestFakeVolumesMatchScheduler holds this to it.

// menuCatalog is the real catalog (internal/menu): the fake validates and
// renders a selection exactly as the api does, {package} items included
// (DECISIONS I-220), so the CLI and dashboard tests see the real shape.
var menuCatalog = sync.OnceValues(menu.Load)

var buildLines = []string{"evaluating configuration", "building", "built"}

// Users.

type meView struct {
	User
	TZ        string      `json:"tz"`
	CreatedAt time.Time   `json:"created_at"`
	Billing   billingView `json:"billing"`
	Limits    limitsView  `json:"limits"`
	Notify    notifyView  `json:"notify"`
	GitHub    githubView  `json:"github"`
	// Waitlist is the place on the waitlist, null when not waiting
	// (DECISIONS I-269, I-290).
	Waitlist *WaitlistPlace `json:"waitlist"`
	// NewMachineRuntime is what a create without guest_runtime makes.
	NewMachineRuntime string `json:"new_machine_runtime"`
}

// billingView is GET /me's billing block: a projection of the subscription
// (I-289). trial_credit_cents is always 0 and has_card means a
// subscription exists; both are kept one release.
type billingView struct {
	Status           string     `json:"status"`
	Plan             *string    `json:"plan"`
	BillingInterval  *string    `json:"billing_interval"`
	Seats            int        `json:"seats"`
	PeriodEnd        *time.Time `json:"period_end"`
	TrialEnd         *time.Time `json:"trial_end"`
	CancelAt         *time.Time `json:"cancel_at"`
	HasCard          bool       `json:"has_card"`
	TrialCreditCents int64      `json:"trial_credit_cents"`
	// OwnTrial is the Own hardware trial, {days, ends_at} (I-1814).
	OwnTrial map[string]any `json:"own_trial"`
	// Pass is a hosted trial pass or cardless cloud trial (I-2111, I-2361).
	Pass *PassGrantView `json:"pass"`
	// CloudTrial is cardless 7-day Cloud Solo trial eligibility (I-2361).
	CloudTrial *CloudTrialStatusView `json:"cloud_trial,omitempty"`
}

type limitsView struct {
	Projects int `json:"projects"`
	XL       int `json:"xl"`
	MemoryGB int `json:"memory_gb"`
	DiskGB   int `json:"disk_gb"`
	EgressGB int `json:"egress_gb"`
	// Hosts is how many hosts of their own the account may register
	// (billing.Gate.HostsAllowed, I-1364), which POST /hosts refuses
	// past (I-1366).
	Hosts int `json:"hosts"`
}

type notifyView struct {
	Email   bool       `json:"email"`
	NtfyURL *string    `json:"ntfy_url"`
	GChat   *gchatView `json:"gchat"`
	Slack   *slackView `json:"slack"`
	// Push is browser notifications (I-1926): the fake always has a key.
	Push *pushView `json:"push"`
}

// githubView is GET /me's github (I-1340, I-1342, I-1872): how the
// machines reach GitHub, whether a laptop may copy the account's GitHub
// CLI login (login_copy, kept for one release as mode == "login"), and
// what GitHub said about its GH_TOKEN. Never the token.
type githubView struct {
	Mode string `json:"mode"`
	// Automatic is whether App mode gives each machine its own
	// repository without asking (I-1908).
	Automatic      bool       `json:"automatic"`
	LoginCopy      bool       `json:"login_copy"`
	TokenExpiresAt *time.Time `json:"token_expires_at"`
}

// gchatView is notify.gchat: the space, never the webhook URL (I-692).
type gchatView struct {
	Space    string     `json:"space"`
	BrokenAt *time.Time `json:"broken_at"`
}

func (f *Fake) meOf(u *userRec) meView {
	v := meView{User: u.User, TZ: u.TZ, CreatedAt: u.CreatedAt,
		Billing:  f.meBilling(),
		Limits:   f.meLimits(),
		Notify:   notifyView{Email: u.NotifyEmail, Push: pushOf(u)},
		GitHub:   githubView{Mode: u.GhMode, Automatic: !u.GhAutomaticOff, LoginCopy: u.GhMode == ghModeLogin, TokenExpiresAt: u.GhTokenExpiresAt},
		Waitlist: f.bill.waitlist, NewMachineRuntime: "nix"}
	if f.defaultRuntime == "erofs" {
		v.NewMachineRuntime = "erofs"
	}
	if u.NtfyURL != "" {
		url := u.NtfyURL
		v.Notify.NtfyURL = &url
	}
	if _, space, err := notify.CanonicalGChatURL(u.GChatURL); err == nil {
		v.Notify.GChat = &gchatView{Space: space, BrokenAt: u.GChatBrokenAt}
	}
	if u.SlackPending {
		u.Slack, u.SlackPending = &fakeSlack{Workspace: "Repose", TeamID: "T0FAKE"}, false
	}
	if s := u.Slack; s != nil {
		v.Notify.Slack = &slackView{Workspace: s.Workspace, TeamID: s.TeamID, BrokenAt: s.BrokenAt}
		if s.Channel != nil {
			c := *s.Channel
			v.Notify.Slack.Channel = &c
		}
	}
	return v
}

func (f *Fake) getMe(w http.ResponseWriter, r *http.Request) *apiError {
	if t := tokenFrom(r); t != nil {
		// A call made with an API token learns which (I-1314).
		b, _ := json.Marshal(f.meOf(userFrom(r)))
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		m["token"] = tokenMeView(t)
		writeJSON(w, http.StatusOK, m)
		return nil
	}
	writeJSON(w, http.StatusOK, f.meOf(userFrom(r)))
	return nil
}

func (f *Fake) patchMe(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		TZ     *string `json:"tz"`
		Notify *struct {
			Email        *bool           `json:"email"`
			NtfyURL      json.RawMessage `json:"ntfy_url"`
			GChatURL     json.RawMessage `json:"gchat_url"`
			HoldSeconds  *int            `json:"hold_seconds"`
			Slack        json.RawMessage `json:"slack"`
			SlackChannel json.RawMessage `json:"slack_channel"`
		} `json:"notify"`
		GitHub *struct {
			Mode           *string         `json:"mode"`
			Automatic      *bool           `json:"automatic"`
			LoginCopy      *bool           `json:"login_copy"`
			TokenExpiresAt json.RawMessage `json:"token_expires_at"`
		} `json:"github"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	u := userFrom(r)
	if body.TZ != nil {
		if _, err := time.LoadLocation(*body.TZ); err != nil || *body.TZ == "" {
			return invalid("tz: unknown time zone")
		}
		u.TZ = *body.TZ
	}
	if body.Notify != nil {
		if body.Notify.Email != nil {
			u.NotifyEmail = *body.Notify.Email
		}
		if len(body.Notify.NtfyURL) > 0 {
			var url *string
			if err := json.Unmarshal(body.Notify.NtfyURL, &url); err != nil {
				return invalid("notify.ntfy_url: string or null")
			}
			if url == nil {
				u.NtfyURL = ""
			} else if !strings.HasPrefix(*url, "https://") && !strings.HasPrefix(*url, "http://") {
				return invalid("notify.ntfy_url: must be an http(s) URL")
			} else if pu, err := neturl.Parse(*url); err != nil {
				return invalid("notify.ntfy_url: must be an http(s) URL")
			} else if m := notify.NtfyURLProblem(pu); m != "" {
				// The api's refusal (I-2040), so the CLI's tests meet it.
				return invalid("%s", m)
			} else {
				u.NtfyURL = *url
			}
		}
		if e := f.setSlack(u, body.Notify.Slack, body.Notify.SlackChannel); e != nil {
			return e
		}
		if len(body.Notify.GChatURL) > 0 {
			var url *string
			if err := json.Unmarshal(body.Notify.GChatURL, &url); err != nil {
				return invalid("gchat_url must be a string or null")
			}
			if url == nil || strings.TrimSpace(*url) == "" {
				u.GChatURL, u.GChatBrokenAt = "", nil
			} else {
				// The api's own check and canonical form (I-692).
				canonical, _, err := notify.CanonicalGChatURL(*url)
				if err != nil {
					return invalid("%s", notify.ErrGChatURL.Error())
				}
				u.GChatURL, u.GChatBrokenAt = canonical, nil
			}
		}
	}
	if body.GitHub != nil {
		var expires *time.Time
		if len(body.GitHub.TokenExpiresAt) > 0 {
			if err := json.Unmarshal(body.GitHub.TokenExpiresAt, &expires); err != nil {
				return invalid("token_expires_at must be a time or null")
			}
			if expires != nil && (expires.Before(time.Now().Add(-24*time.Hour)) || expires.After(time.Now().AddDate(10, 0, 0))) {
				return invalid("token_expires_at is not a plausible expiry")
			}
		}
		// The mode is checked before anything is written, so a refused
		// PATCH changes nothing.
		mode := u.GhMode
		switch {
		case body.GitHub.Mode != nil:
			mode = *body.GitHub.Mode
		case body.GitHub.LoginCopy != nil && *body.GitHub.LoginCopy:
			mode = ghModeLogin
		case body.GitHub.LoginCopy != nil && u.GhMode != ghModeApp:
			mode = ghModeNone
		}
		if e := f.checkGhMode(u, mode); e != nil {
			return e
		}
		if body.GitHub.Automatic != nil {
			f.setGhAutomatic(u, *body.GitHub.Automatic)
		}
		f.setGhMode(u, mode)
		if len(body.GitHub.TokenExpiresAt) > 0 {
			u.GhTokenExpiresAt = expires
		}
	}
	writeJSON(w, http.StatusOK, f.meOf(u))
	return nil
}

func (f *Fake) deleteMe(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	u.Cancelling = true
	for _, p := range f.projects {
		if p.owner == u.ID && !p.destroyed && p.State == "running" {
			f.stop(p, true)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "cancelling", "retention_days": retentionDays})
	return nil
}

// notifyUnsubscribe fakes the signed-token check with the token being the
// user id itself: this fixture has no HMAC key to sign against, and no CLI
// or dashboard code ever calls this route (a user's browser does, from an
// email), so a real signature has nothing to prove here.
func (f *Fake) notifyUnsubscribe(w http.ResponseWriter, r *http.Request) *apiError {
	// The token is the user id here. GET only shows the confirmation, as
	// the api does (I-442); POST turns email off.
	u, ok := f.users[r.FormValue("token")]
	if !ok {
		return errf("invalid", "this unsubscribe link is not valid")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodPost {
		_, _ = w.Write([]byte("Unsubscribe from repose email notifications? POST to this URL to confirm.\n"))
		return nil
	}
	u.NotifyEmail = false
	_, _ = w.Write([]byte("You have been unsubscribed from repose email notifications.\n"))
	return nil
}

func (f *Fake) notifyTest(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	// As the real api: a channel that is off is left out, and a failed
	// ntfy says why (I-622). A URL with "fail" in it fails, for tests.
	res := map[string]string{}
	if u.NotifyEmail {
		res["email"] = "ok"
	}
	if u.NtfyURL != "" {
		res["ntfy"] = "ok"
		if strings.Contains(u.NtfyURL, "fail") {
			res["ntfy"], res["ntfy_error"] = "error", "the server answered 403"
		}
	}
	// A webhook whose token starts with "fail" is refused and marked
	// broken; one that gets through clears the mark (I-692).
	if u.GChatURL != "" {
		res["gchat"] = "ok"
		if strings.Contains(u.GChatURL, "token=fail") {
			res["gchat"], res["gchat_error"] = "error", "the server answered 403: the webhook was deleted, or its space removed it"
			if u.GChatBrokenAt == nil {
				now := time.Now().UTC()
				u.GChatBrokenAt = &now
			}
		} else {
			u.GChatBrokenAt = nil
		}
	}
	// Browser notifications reach every browser that has them on (I-1926).
	if len(u.PushDevices) > 0 {
		res["webpush"] = "ok"
	}
	// Slack's test goes through unless the install is broken (I-1800).
	if s := u.Slack; s != nil {
		res["slack"] = "ok"
		if s.BrokenAt != nil {
			res["slack"], res["slack_error"] = "error", "Slack answered token_revoked"
		}
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// Projects.

func slugOf(name string) string {
	s := slugStripRe.ReplaceAllString(strings.ToLower(name), "-")
	s = strings.Trim(slugRunRe.ReplaceAllString(s, "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// project finds a live project the user owns by UUID or slug (ENG-432);
// anything else is not_found so a stranger cannot tell a foreign id from a
// missing one.
func (f *Fake) project(u *userRec, id string) (*project, *apiError) {
	if p, ok := f.projects[id]; ok {
		if p.owner != u.ID || p.destroyed {
			return nil, notFound("project")
		}
		return p, nil
	}
	for _, p := range f.projects {
		if p.owner == u.ID && !p.destroyed && p.Slug == id {
			return p, nil
		}
	}
	return nil, notFound("project")
}

// projectAny is project, but a destroyed one is still visible (its last
// snapshot is kept for retentionDays).
func (f *Fake) projectAny(u *userRec, id string) (*project, *apiError) {
	if p, ok := f.projects[id]; ok {
		if p.owner != u.ID {
			return nil, notFound("project")
		}
		return p, nil
	}
	var destroyed *project
	for _, p := range f.projects {
		if p.owner != u.ID || p.Slug != id {
			continue
		}
		if !p.destroyed {
			return p, nil
		}
		if destroyed == nil || p.destroyedAt.After(destroyed.destroyedAt) {
			destroyed = p
		}
	}
	if destroyed != nil {
		return destroyed, nil
	}
	return nil, notFound("project")
}

func (f *Fake) userProjects(u *userRec) []*project {
	var out []*project
	for _, p := range f.projects {
		if p.owner == u.ID && !p.destroyed {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (f *Fake) event(p *project, kind, agent, summary string) *Event {
	ev := &Event{ID: f.nextID(), TS: f.now(), Kind: kind, Agent: agent, Summary: summary}
	p.events = append(p.events, ev)
	return ev
}

func (f *Fake) newOp(p *project, kind string) *op {
	o := &op{id: f.nextID(), projectID: p.ID, kind: kind, created: f.now()}
	o.State = "done"
	o.LogURL = fmt.Sprintf("%s/v1/projects/%s/ops/%s/log", f.Server.URL, p.ID, o.id)
	f.ops[o.id] = o
	return o
}

func opResult(w http.ResponseWriter, o *op) *apiError {
	writeJSON(w, http.StatusAccepted, map[string]string{"op_id": o.id})
	return nil
}

func (f *Fake) run(p *project) {
	now := f.now()
	p.State = "running"
	if p.HostID == "" {
		// A project placed on a host the account owns stays there; one
		// placed nowhere yet runs on the fleet's host.
		p.HostID = hostID
	}
	if p.GuestIP == "" {
		f.ipSeq++
		p.GuestIP = fmt.Sprintf("10.64.4.%d", 10+f.ipSeq)
	}
	p.StartedAt = &now
	p.Signals = &Signals{Agents: []AgentSignal{}, GuestdOK: true}
	if p.GuestRuntime == "erofs" && p.PendingBaseVersion != nil {
		// The boot takes the pending base and clears the mark, as the
		// api's onErofsBooted does from booted_base_version (I-1464).
		p.BaseVersion, p.PendingBaseVersion = *p.PendingBaseVersion, nil
	}
	// The api's event for a state change: kind guest_state_changed, the
	// state as its summary (internal/api/events, I-609).
	f.event(p, "guest_state_changed", "", "running")
}

func (f *Fake) snapshot(p *project, reason string) *Snapshot {
	s := &Snapshot{ID: f.nextID(), CreatedAt: f.now(), Bytes: p.DiskUsedBytes, Reason: reason, hostID: p.HostID}
	p.snapshots = append(p.snapshots, s)
	at := s.CreatedAt
	p.LastSnapshotAt = &at
	f.event(p, "snapshot.created", "", "snapshot taken ("+reason+")")
	return s
}

// stop stops p and returns the snapshot it took, or nil.
func (f *Fake) stop(p *project, snapshot bool) *Snapshot {
	var s *Snapshot
	if p.State == "running" && snapshot {
		s = f.snapshot(p, "stop")
	}
	// started_at stays: the api's store sets it on the way to running
	// and keeps it through a stop.
	p.State = "stopped"
	p.Signals = nil
	p.GuestIP = ""
	f.event(p, "guest_state_changed", "", "stopped")
	return s
}

func (f *Fake) create(u *userRec, name, remoteURL, class string) (*project, *apiError) {
	return f.createGated(u, name, remoteURL, class, class, false)
}

// createGated is create with the class the memory gate is asked about:
// "" for a project that is not started, as a restore with start: false
// (the api's gateClass).
//
// own is a create that placement puts on a host the account owns, which
// counts nothing against the plan (I-1704): only the account's standing
// is gated.
func (f *Fake) createGated(u *userRec, name, remoteURL, class, gateClass string, own bool) (*project, *apiError) {
	if !nameRe.MatchString(name) {
		return nil, invalid("name: must match [A-Za-z0-9._-]{1,64}")
	}
	if _, ok := classes[class]; !ok {
		return nil, invalid("class: must be one of tiny, small, large, xl")
	}
	slug := slugOf(name)
	if slug == "" {
		return nil, invalid("name: yields an empty slug")
	}
	// Auto-activate cardless Cloud Solo trial on first fleet create when eligible
	// and the requested machine fits Solo trial limits (DECISIONS I-2361).
	autoActivated := false
	if !own && f.bill.mode == BillingNone && f.activePassPlan() == nil {
		if ct := f.cloudTrialJSON(); ct != nil && ct.Eligible {
			if classGB[class] > ct.MemoryGB {
				return nil, errf("payment_required", "Your Solo free trial runs %d GB at once and an %s machine needs %d GB. Upgrade to Plus at %s/billing.", ct.MemoryGB, class, classGB[class], FakeDashboard).
					withDetail(map[string]any{"reason": "plan_limit", "need_gb": classGB[class], "limit_gb": ct.MemoryGB})
			}
			if _, ae := f.activateCloudTrialLocked(); ae != nil {
				return nil, ae
			}
			autoActivated = true
		}
	}
	// The billing gate runs on every create and restore as on a
	// start (I-290): no plan, no compute; a plan, its memory and disk.
	gate := f.gate(u, gateClass, &diskAsk{addGB: newProjectHeldGB, volumeBytes: classes[class]}, nil)
	if own {
		gate = f.ownGate(u, nil)
	}
	if gate != nil {
		if autoActivated {
			f.bill.pass = nil
			if f.bill.seatsHeld > 0 {
				f.bill.seatsHeld--
			}
			if f.bill.trialSeatsHeld > 0 {
				f.bill.trialSeatsHeld--
			}
		}
		return nil, gate
	}
	if e := f.projectCap(u, 1); e != nil {
		return nil, e
	}
	for _, p := range f.userProjects(u) {
		switch {
		case p.Name == name:
			return nil, errf("conflict", "a project named %q exists", name).withDetail(map[string]any{"project_id": p.ID})
		case p.Slug == slug:
			return nil, errf("conflict", "project %q has the same slug %q", p.Name, slug).withDetail(map[string]any{"project_id": p.ID})
		case remoteURL != "" && p.RemoteURL == remoteURL:
			return nil, errf("conflict", "project %q already tracks %s", p.Name, remoteURL).withDetail(map[string]any{"project_id": p.ID})
		}
	}
	now := f.now()
	p := &project{
		Project: Project{
			ID: f.nextID(), Name: name, Slug: slug, RemoteURL: remoteURL, Class: class,
			State: "creating", AgentDefault: "claude", BaseVersion: baseVersion, Multiplexer: multiplexer.Tmux, Placement: "own", GuestRuntime: "nix",
			VolumeBytes: classes[class], DiskUsedBytes: 1 << 30, CreatedAt: now,
			RootUsedBytes: 1 << 30, RootSizeBytes: classes[class] - classes[class]/40,
		},
		owner:     u.ID,
		secrets:   map[string]*SecretMeta{},
		eventKeys: map[string]bool{},
	}
	rev := &Revision{ID: f.nextID(), CreatedAt: now, Status: "applied", Fragment: fakeDefaultFragment, BaseVersion: baseVersion, AppliedAt: &now}
	p.revisions = append(p.revisions, rev)
	p.ConfigRevisionID = rev.ID
	f.projects[p.ID] = p
	f.event(p, "project.created", "", "project created as "+class)
	if !f.createWaits {
		f.run(p)
	}
	return p, nil
}

func (f *Fake) listProjects(w http.ResponseWriter, r *http.Request) *apiError {
	out := []Project{}
	bound := tokenFrom(r)
	for _, p := range f.userProjects(userFrom(r)) {
		// A project-bound token sees its one project (I-1318).
		if bound != nil && bound.Project != nil && bound.Project.ID != p.ID {
			continue
		}
		out = append(out, f.out(p))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) createProject(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Name         string `json:"name"`
		RemoteURL    string `json:"remote_url"`
		Class        string `json:"class"`
		TZ           string `json:"tz"`
		AgentDefault string `json:"agent_default"`
		ExpiresIn    *int64 `json:"expires_in_s"`
		// CheckoutRemote is a temporary project's checkout remote (I-1918).
		CheckoutRemote *string `json:"checkout_remote"`
		// PersonalOptOut keeps machine.nix off (I-490).
		PersonalOptOut bool `json:"personal_opt_out"`
		// Multiplexer is tmux (the default) or herdr (I-502).
		Multiplexer *string `json:"multiplexer"`
		// Placement is own (the default) or hosted (I-1366).
		Placement *string `json:"placement"`
		// Host names one host the account owns, by id or name (I-1584).
		Host *string `json:"host"`
		// GuestRuntime is nix or erofs (I-1462).
		GuestRuntime *string `json:"guest_runtime"`
		// StartAgent as the api (I-1702).
		StartAgent bool `json:"start_agent"`
		// RetiredRemoteControl is read and dropped, as the api does for
		// one release (I-2614).
		RetiredRemoteControl bool `json:"remote_control"`
		// Clone clones the remote at the first start (I-1968).
		Clone bool `json:"clone"`
		// GPU enables opt-in Apple Silicon GPU passthrough (I-2808).
		GPU                  bool     `json:"gpu"`
		SwapFreezeProjectID  string   `json:"swap_freeze_project_id"`
		SwapFreezeProjectIDs []string `json:"swap_freeze_project_ids"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.CheckoutRemote != nil && body.ExpiresIn == nil {
		return invalid("checkout_remote goes with expires_in_s")
	}
	if body.StartAgent {
		agent := body.AgentDefault
		if agent == "" {
			agent = "claude"
		}
		if e := checkAgentChoice(agent); e != nil {
			return e
		}
		if body.Multiplexer != nil && *body.Multiplexer == multiplexer.Herdr {
			return invalid("start_agent starts an agent in tmux; a herdr machine starts one with `repose run`").withDetail(map[string]any{"reason": "start_agent"})
		}
	}
	if body.StartAgent && body.Clone {
		return invalid("start_agent goes without clone: an agent started with the create opens before the clone lands. Start it once the clone is done.").withDetail(map[string]any{"reason": "start_agent"})
	}
	runtime, e := f.createRuntime(body.GuestRuntime)
	if e != nil {
		return e
	}
	// agent_default is refused for a new NixOS machine, started or not,
	// in the api's create sentence.
	if body.AgentDefault == "agy" && runtime != "erofs" {
		return invalid("Antigravity CLI is only on the Ubuntu base, and new machines here run the older NixOS base. Choose another agent.").withDetail(map[string]any{"reason": "agent_not_on_base"})
	}
	if body.Multiplexer != nil {
		if e := checkMultiplexer(*body.Multiplexer); e != nil {
			return e
		}
		if *body.Multiplexer == multiplexer.Herdr {
			if e := f.herdrGate(slugOf(body.Name), "", true); e != nil {
				return e
			}
		}
	}
	if body.Placement != nil {
		if *body.Placement != "own" && *body.Placement != "hosted" {
			return invalid("placement must be own or hosted").withDetail(map[string]any{"reason": "placement"})
		}
		// A plan that sells no fleet memory cannot ask for a machine on
		// repose's own hosts (I-1366): the Own hardware plan, or an
		// account whose host limit a test set above zero.
		// With no plan the gate answers first, as the api's create does:
		// subscription_required, not this.
		if *body.Placement == "hosted" && !f.hostedAllowed() && f.bill.mode != BillingNone {
			return errf("payment_required", "Your plan runs machines on your own host. Choose a plan at %s/billing to run one on repose's servers.", FakeDashboard).
				withDetail(map[string]any{"reason": "hosted_plan_required"})
		}
	}
	if body.TZ != "" {
		if _, err := time.LoadLocation(body.TZ); err != nil {
			return invalid("tz: unknown time zone")
		}
	}
	// A temporary project (DECISIONS I-347): 600..86400 seconds, no remote.
	if body.ExpiresIn != nil && (*body.ExpiresIn < 600 || *body.ExpiresIn > 86400) {
		return invalid("expires_in_s must be between 600 and 86400")
	}
	if body.ExpiresIn != nil && body.RemoteURL != "" {
		return invalid("a temporary project has no remote_url")
	}
	u := userFrom(r)
	var cloneRepo, cloneCheckout string
	if body.Clone {
		from := body.RemoteURL
		if from == "" && body.CheckoutRemote != nil {
			from = *body.CheckoutRemote
		}
		var e *apiError
		if cloneRepo, cloneCheckout, e = f.cloneCheck(u, from); e != nil {
			return e
		}
	}
	placement := "own"
	if body.Placement != nil {
		placement = *body.Placement
	}
	// Placement answers before the row is kept (DECISIONS I-1390): a
	// host the account owns takes an `own` project when it is online and
	// refuses it in the api's words when it is not, so a refused create
	// strands nothing.
	pin, e := f.hostPin(u, body.Host, placement)
	if e != nil {
		return e
	}
	if body.GPU {
		if e := f.checkCreateGPU(u, placement, pin); e != nil {
			return e
		}
	}
	if e := f.refuseNoRuntimeHost(runtime); e != nil {
		return e
	}
	ownHostID, waitFor, e := f.placeNew(u, body.Class, placement, pin, body.GPU)
	if e != nil {
		return e
	}
	if body.SwapFreezeProjectID != "" || len(body.SwapFreezeProjectIDs) > 0 {
		if _, e := f.swapFreezeProjects(u, "", body.SwapFreezeProjectID, body.SwapFreezeProjectIDs); e != nil {
			return e
		}
	}
	// A create that waits for its host is made but not run (I-1700).
	f.createWaits = waitFor != nil
	p, e := f.createGated(u, body.Name, body.RemoteURL, body.Class, body.Class, ownHostID != "")
	f.createWaits = false
	if e != nil {
		return e
	}
	p.Placement = placement
	p.GuestRuntime = runtime
	p.GPU = body.GPU
	if ownHostID != "" {
		p.HostID, p.HostName = ownHostID, f.ownedHostName(ownHostID)
		if !f.out(p).Sized {
			// No size on a host that shares, the disk included (I-1654).
			p.Class, p.VolumeBytes = "large", 40<<30
		}
	}
	if body.ExpiresIn != nil {
		t := f.now().Add(time.Duration(*body.ExpiresIn) * time.Second)
		p.ExpiresAt = &t
	}
	if body.CheckoutRemote != nil {
		p.checkoutRemote = *body.CheckoutRemote
	}
	if cloneRepo != "" {
		p.CloneRepository, p.Checkout = &cloneRepo, &cloneCheckout
	}
	if body.TZ != "" {
		z := body.TZ
		p.TZ = &z
	}
	if body.AgentDefault != "" {
		p.AgentDefault = body.AgentDefault
	}
	p.PersonalOptOut = body.PersonalOptOut
	if body.Multiplexer != nil {
		p.Multiplexer = *body.Multiplexer
	}
	if cur := f.currentPersonal(u); cur != nil && cur.Fragment != "" && !body.PersonalOptOut {
		if rev := p.revision(p.ConfigRevisionID); rev != nil {
			rev.Personal, rev.personalText = true, cur.Fragment
		}
	}
	if waitFor != nil {
		// The account's host is still installing: the create waits for
		// it, creating, and SetOwnedHostState or its removal settles it
		// (I-1700).
		o := f.newOp(p, "create")
		o.State = "running"
		p.State, p.OpID = "creating", o.id
		p.waitHost, p.waitOp = waitFor.ID, o.id
		writeJSON(w, http.StatusCreated, f.out(p))
		return nil
	}
	if msg := f.refuseCreate; msg != "" {
		// The host refused it (I-1648): the op says why, and the project
		// is removed, as the api's onFail does.
		f.refuseCreate = ""
		o := f.newOp(p, "create")
		o.State, o.Error = "error", msg
		p.State = "creating"
		p.OpID = o.id
		out := f.out(p)
		p.OpID = ""
		p.State, p.destroyed, p.destroyedAt, p.HostID, p.HostName = "destroyed", true, f.now(), "", ""
		le := createRefusedPrefix + msg
		p.LastError = &le
		writeJSON(w, http.StatusCreated, out)
		return nil
	}
	if f.opts.CreateDelay > 0 {
		// Under f.mu already (ServeHTTP); only the goroutine takes it.
		o := f.newOp(p, "create")
		o.State = "running"
		p.State = "creating"
		p.OpID = o.id
		out := p.Project
		// The engine's create op builds first, so a project read back a
		// moment after the create is "building", not "creating"
		// (DECISIONS I-114); the fake shows the same sequence.
		p.State = "building"
		go func() {
			time.Sleep(f.opts.CreateDelay)
			f.mu.Lock()
			defer f.mu.Unlock()
			p.OpID = ""
			f.run(p)
			if body.StartAgent {
				o.Result = f.startAgentOn(p, p.AgentDefault)
			}
			o.State = "done"
		}()
		writeJSON(w, http.StatusCreated, out)
		return nil
	}
	if body.StartAgent {
		// The api's create ends with the agent's start (I-1702); the
		// fake's create is done at once, so is the agent.
		o := f.newOp(p, "create")
		o.Result = f.startAgentOn(p, p.AgentDefault)
		out := f.out(p)
		out.OpID = o.id
		writeJSON(w, http.StatusCreated, out)
		return nil
	}
	writeJSON(w, http.StatusCreated, f.out(p))
	return nil
}

// fakeAgents are the agents a machine ships (the api's startableAgents).
var fakeAgents = []string{"claude", "opencode", "codex", "gemini", "agy", "pi"}

// fakeAgentOnRuntime is the api's agentOnRuntime: agy on a machine that
// is not on the Ubuntu base (I-1762), in the api's sentence.
func fakeAgentOnRuntime(agent, runtime string) *apiError {
	if agent == "agy" && runtime != "erofs" {
		return invalid("Antigravity CLI is only on the Ubuntu base, and this machine runs the older NixOS base.").withDetail(map[string]any{"reason": "agent_not_on_base"})
	}
	return nil
}

// checkAgentChoice is the api's agentChoice refusals (I-1702).
func checkAgentChoice(agent string) *apiError {
	if !slices.Contains(fakeAgents, agent) {
		return invalid("agent must be one of claude, opencode, codex, gemini, agy, pi").withDetail(map[string]any{"reason": "agent"})
	}
	return nil
}

// startAgentOn opens agent's window on p as hostd's StartAgent does: a
// window of that name already open is left alone and answered existed
// (I-1702). The new agent is idle at its prompt, as an agent that has
// just started is. The answer is the agent op's result.
func (f *Fake) startAgentOn(p *project, agent string) map[string]any {
	if agent == "" {
		agent = "claude"
	}
	if p.Signals == nil {
		p.Signals = &Signals{GuestdOK: true}
	}
	for _, a := range p.Signals.Agents {
		if a.Window == agent {
			return map[string]any{"agent": agent, "window": agent, "existed": true}
		}
	}
	p.Signals.Agents = append(p.Signals.Agents, AgentSignal{Agent: agent, Window: agent, State: "idle", Terminal: "tmux:" + agent})
	f.agentStarts++
	return map[string]any{"agent": agent, "window": agent, "existed": false}
}

// startAgent is POST /v1/projects/{id}/agents (I-1702), with the api's
// refusals.
func (f *Fake) startAgent(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	var body struct {
		Agent string `json:"agent"`
		// RetiredRemoteControl is read and dropped, as the api does for
		// one release (I-2614).
		RetiredRemoteControl bool `json:"remote_control"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	agent := body.Agent
	if agent == "" {
		agent = p.AgentDefault
	}
	if agent == "" {
		agent = "claude"
	}
	if e := checkAgentChoice(agent); e != nil {
		return e
	}
	if e := fakeAgentOnRuntime(agent, p.GuestRuntime); e != nil {
		return e
	}
	if p.Multiplexer == multiplexer.Herdr {
		return errf("conflict", "%s's terminals are herdr's; start an agent there with `repose run`", p.Slug).withDetail(map[string]any{"reason": "herdr"})
	}
	if p.State != "running" {
		return errf("conflict", "%s is %s; start it first", p.Slug, p.State).withDetail(map[string]any{"reason": "not_running", "state": p.State})
	}
	o := f.newOp(p, "agent")
	if msg := f.agentFails; msg != "" {
		o.State, o.Error = "error", msg
	} else {
		p.Resting = nil
		o.Result = f.startAgentOn(p, agent)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"op_id": o.id, "agent": agent})
	return nil
}

// SetAgentFailure makes every agent op fail with msg ("" puts success
// back), as a hostd that refuses StartAgent does.
func (f *Fake) SetAgentFailure(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentFails = msg
}

// AgentStarts is how many agent windows the fake has opened.
func (f *Fake) AgentStarts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agentStarts
}

// createRefusedPrefix is the api's ops.CreateRefusedPrefix (I-1648).
const createRefusedPrefix = "create_refused: "

func (f *Fake) getProject(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		// A project whose create the host refused reads as not created,
		// and why (the api's notCreated, I-1648).
		if gone, ae := f.projectAny(userFrom(r), r.PathValue("id")); ae == nil && gone.destroyed && gone.LastError != nil {
			if why, ok := strings.CutPrefix(*gone.LastError, createRefusedPrefix); ok {
				return errf("not_found", "%s was not created: %s", gone.Slug, why).withDetail(map[string]any{"reason": "create_refused"})
			}
		}
		return e
	}
	out := f.out(p)
	if f.opts.NoProjectOpID {
		out.OpID = ""
	}
	writeJSON(w, http.StatusOK, out)
	if fn := f.onGet[p.ID]; fn != nil && fn(&p.Project) {
		// Under f.mu (ServeHTTP), after the answer is written: what fn
		// changed is what the next read sees.
		delete(f.onGet, p.ID)
	}
	return nil
}

func (f *Fake) patchProject(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Class           *string `json:"class"`
		HoldBaseUpdates *bool   `json:"hold_base_updates"`
		AgentDefault    *string `json:"agent_default"`
		TZ              *string `json:"tz"`
		// Only null: `repose keep` (DECISIONS I-347).
		ExpiresAt json.RawMessage `json:"expires_at"`
		// A temporary project's new lifetime from now (I-612).
		ExpiresIn *int64 `json:"expires_in_s"`
		// machine.nix off or back on (I-490).
		PersonalOptOut *bool `json:"personal_opt_out"`
		// What the next start runs (I-502).
		Multiplexer *string `json:"multiplexer"`
		// Kept out of the rest rule, effective at once (I-820).
		KeepAwake *bool `json:"keep_awake"`
		// The checkout's name the CLI found on the machine (I-1610).
		Checkout *string `json:"checkout"`
		// Opt-in Apple Silicon GPU passthrough toggle (I-2808).
		GPU *bool `json:"gpu"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	// Checked before anything changes, as the api does.
	if body.AgentDefault != nil {
		if e := fakeAgentOnRuntime(*body.AgentDefault, p.GuestRuntime); e != nil {
			return e
		}
	}
	if body.Checkout != nil && !checkoutname.Valid(*body.Checkout) {
		return invalid("checkout must be a folder name of letters, digits, '.', '_' and '-', at most 100 characters, or empty")
	}
	if body.Checkout != nil {
		c := *body.Checkout
		p.Checkout = &c
	}
	if body.Multiplexer != nil {
		// Checked before anything changes, as the api does.
		if e := checkMultiplexer(*body.Multiplexer); e != nil {
			return e
		}
		if p.State == "destroying" {
			return errf("conflict", "%s is being destroyed", p.Slug)
		}
		if *body.Multiplexer == multiplexer.Herdr {
			if e := f.herdrGate(p.Slug, p.BaseVersion, false); e != nil {
				return e
			}
		}
	}
	if len(body.ExpiresAt) > 0 && body.ExpiresIn != nil {
		return invalid("expires_at: null and expires_in_s cannot both be sent")
	}
	if len(body.ExpiresAt) > 0 {
		if strings.TrimSpace(string(body.ExpiresAt)) != "null" {
			return invalid("expires_at can only be set to null, which keeps a temporary project")
		}
		if p.State == "destroying" {
			return errf("conflict", "%s is already being destroyed", p.Slug)
		}
		p.ExpiresAt = nil
	}
	if body.ExpiresIn != nil {
		if *body.ExpiresIn < 600 || *body.ExpiresIn > 86400 {
			return invalid("expires_in_s must be between 600 and 86400")
		}
		if p.ExpiresAt == nil {
			return invalid("expires_in_s applies only to a temporary project")
		}
		if p.State == "destroying" {
			return errf("conflict", "%s is already being destroyed", p.Slug)
		}
		t := f.now().Add(time.Duration(*body.ExpiresIn) * time.Second)
		p.ExpiresAt = &t
	}
	if body.TZ != nil {
		if _, err := time.LoadLocation(*body.TZ); err != nil || *body.TZ == "" {
			return invalid("tz: unknown time zone")
		}
		z := *body.TZ
		p.TZ = &z
	}
	if body.Class != nil && *body.Class != p.Class {
		if _, ok := classes[*body.Class]; !ok {
			return invalid("class: must be one of tiny, small, large, xl")
		}
		if p.State != "stopped" {
			return invalid("class: change requires the project to be stopped").withDetail(map[string]any{"state": p.State})
		}
		p.Class = *body.Class
	}
	if body.GPU != nil && *body.GPU != p.GPU {
		if p.State != "stopped" {
			return errf("conflict", "changing GPU requires the project to be stopped")
		}
		if *body.GPU {
			if e := f.checkPatchGPU(userFrom(r), p); e != nil {
				return e
			}
		}
		p.GPU = *body.GPU
	}
	if body.HoldBaseUpdates != nil {
		p.HoldBaseUpdates = *body.HoldBaseUpdates
	}
	if body.KeepAwake != nil {
		p.KeepAwake = *body.KeepAwake
		// Effective at once, as the api's is: a machine already frozen
		// when the switch goes on wakes now (I-820).
		if p.KeepAwake {
			p.Resting = nil
		}
	}
	if body.PersonalOptOut != nil {
		f.setPersonalOptOut(userFrom(r), p, *body.PersonalOptOut)
	}
	if body.AgentDefault != nil {
		if *body.AgentDefault == "" {
			return invalid("agent_default: must not be empty")
		}
		p.AgentDefault = *body.AgentDefault
	}
	if body.Multiplexer != nil {
		p.Multiplexer = *body.Multiplexer
	}
	writeJSON(w, http.StatusOK, f.out(p))
	return nil
}

func (f *Fake) destroyProject(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if e := busyStopping(p); e != nil {
		return e
	}
	if p.waitHost != "" {
		// A create still waiting for its host ends here, as the api's
		// CancelRegistrationWait does (I-1700).
		if w := f.ops[p.waitOp]; w != nil {
			w.State, w.Error = "error", "cancelled: the project was removed while it waited for its host"
		}
		p.waitHost, p.waitOp, p.OpID = "", "", ""
	}
	o := f.newOp(p, "destroy")
	if f.opts.DestroyDelay > 0 {
		// Under f.mu already (ServeHTTP); only the goroutine takes it.
		if p.State == "running" {
			f.stop(p, false)
		}
		o.State = "running"
		p.State = "destroying"
		p.OpID = o.id
		p.GuestIP = ""
		go func() {
			time.Sleep(f.opts.DestroyDelay)
			f.mu.Lock()
			defer f.mu.Unlock()
			p.OpID = ""
			f.finishDestroy(p)
			o.State = "done"
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"op_id": o.id, "state": o.State, "final_snapshot": f.finalSnapshot(p)})
		return nil
	}
	snap := f.finalSnapshot(p)
	atRisk := snap && p.ExpiresAt == nil && f.ownedHostAtRisk(p.HostID)
	if size, free := f.ownedHostDisk(p.HostID); size > 0 && free == 0 && snap && p.ExpiresAt == nil {
		// A full pool on a host of the account's own: the api's destroy
		// goes on without its final snapshot and says so (I-1994).
		p.skipFinal = true
		o.Result = map[string]any{"snapshot_skipped": "disk_full"}
	}
	f.finishDestroy(p)
	// api.md: 202 {op_id, state, final_snapshot} (I-156, I-1418); the
	// fake's ops finish at once.
	answer := map[string]any{"op_id": o.id, "state": o.State, "final_snapshot": snap}
	if atRisk {
		answer["final_snapshot_at_risk"] = true
	}
	writeJSON(w, http.StatusAccepted, answer)
	return nil
}

// finalSnapshot mirrors the api's: no snapshot for a temporary project
// (I-347) and none on a host nobody expects back (I-924, I-1418).
func (f *Fake) finalSnapshot(p *project) bool {
	if p.ExpiresAt != nil {
		return false
	}
	if p.HostID == "" {
		return true
	}
	for _, h := range f.ownedHosts {
		if h.ID == p.HostID {
			return h.State != "lost" && h.State != "retired"
		}
	}
	return true
}

// finishDestroy is the end of a destroy: the final snapshot, the volume
// gone, the project destroyed.
func (f *Fake) finishDestroy(p *project) {
	if p.State == "running" {
		f.stop(p, false)
	}
	temporary := p.ExpiresAt != nil
	if !temporary && !p.skipFinal {
		// The real destroy stops, then snapshots the stopped volume (I-165).
		f.snapshot(p, "stop")
	}
	p.goneUnsized = !f.out(p).Sized
	p.goneHostID = p.HostID
	p.State = "destroyed"
	p.HostID = ""
	p.destroyed = true
	p.destroyedAt = f.now()
	p.retained = f.now().Add(retentionDays * 24 * time.Hour)
	if temporary {
		// A temporary project keeps nothing (I-347): every snapshot it has
		// expires now.
		p.retained = f.now()
	}
	for _, s := range p.snapshots {
		if s.ExpiresAt == nil || temporary {
			t := p.retained
			s.ExpiresAt = &t
		}
	}
	if temporary {
		f.event(p, "project.destroyed", "", "volume deleted, no snapshot kept (temporary)")
		return
	}
	f.event(p, "project.destroyed", "", "volume deleted, last snapshot kept 30 days")
}

// ExpireTemporary is the api's reaper at the fake's now (DECISIONS
// I-347): every temporary project whose expires_at has passed is
// destroyed, with no snapshot, and records temp_destroyed. It returns the
// slugs destroyed. The fake has no samples, so nothing holds a destroy.
func (f *Fake) ExpireTemporary() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.projects {
		if p.destroyed || p.ExpiresAt == nil || p.ExpiresAt.After(f.now()) {
			continue
		}
		f.finishDestroy(p)
		f.event(p, "temp_destroyed", "", p.Slug+" was temporary and its time ran out, so it was destroyed. No snapshot was kept.")
		out = append(out, p.Slug)
	}
	sort.Strings(out)
	return out
}

// SetExpiresAt moves a temporary project's end (tests), or makes a
// project temporary.
func (f *Fake) SetExpiresAt(projectID string, t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.projects[projectID]; ok {
		p.ExpiresAt = &t
	}
}

func (f *Fake) startProject(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	var body struct {
		SwapFreezeProjectID  string   `json:"swap_freeze_project_id"`
		SwapFreezeProjectIDs []string `json:"swap_freeze_project_ids"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	if body.SwapFreezeProjectID != "" || len(body.SwapFreezeProjectIDs) > 0 {
		if _, e := f.swapFreezeProjects(userFrom(r), p.ID, body.SwapFreezeProjectID, body.SwapFreezeProjectIDs); e != nil {
			return e
		}
	}
	if p.State == "creating" || p.State == "starting" {
		// What the api answers while the create op is still running.
		return errf("conflict", "%s is already starting", p.Slug)
	}
	if p.HostUnreachable {
		// lifecycle.UnreachableMessage: the machine's disk is on that
		// server.
		return errf("conflict", "%s's server is not answering; machines that were running on it start again by themselves when it is back, and `repose start %s` works then", p.Slug, p.Slug)
	}
	if p.State == "running" && p.Parked != nil {
		// The api's guestdDead is false for a parked machine (I-1672):
		// a start is the conflict any running machine gets.
		return errf("conflict", "%s is already running", p.Slug)
	}
	if p.State == "stopping" {
		// lifecycle.Start's refusal while a stop op is open.
		return errf("conflict", "%s is %s; wait for it to settle", p.Slug, p.State)
	}
	if p.State != "running" {
		if e := f.gate(userFrom(r), p.Class, nil, p); e != nil {
			return e
		}
	}
	o := f.newOp(p, "start")
	restart := p.State == "error" // api.md: a start from error is a restart (I-157)
	if p.State == "running" && p.NotAnswering != nil {
		// A running machine whose guestd is silent is restarted, as the
		// api's guestdDead makes it (I-157, I-1652).
		restart = true
		p.NotAnswering = nil
		p.Signals.GuestdOK = true
	}
	if p.State != "running" && f.opts.StartDelay > 0 {
		// Under f.mu already (ServeHTTP); only the goroutine takes it.
		o.State = "running"
		o.phase = "start_guest"
		o.LogURL = "" // the api has a build log for build and create ops only
		p.State = "starting"
		p.OpID = o.id
		go func() {
			time.Sleep(f.opts.StartDelay)
			f.mu.Lock()
			defer f.mu.Unlock()
			p.OpID = ""
			f.run(p)
			o.State = "done"
			o.phase = ""
			f.endStart(p, o)
		}()
	} else if p.State != "running" {
		f.run(p)
		f.endStart(p, o)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"op_id": o.id, "restart": restart})
	return nil
}

func (f *Fake) stopProject(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Snapshot *bool `json:"snapshot"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State == "stopping" {
		// What the api answers while a stop op is open.
		return errf("conflict", "%s is %s; wait for it to settle", p.Slug, p.State)
	}
	o := f.newOp(p, "stop")
	snapshot := body.Snapshot == nil || *body.Snapshot
	if p.State == "running" && f.opts.StopDelay > 0 {
		// Under f.mu already (ServeHTTP); only the goroutines take it.
		o.State = "running"
		o.phase = "stop_guest"
		o.LogURL = ""
		// The api's project read names the op pending or running (I-722).
		p.OpID = o.id
		if f.opts.StopPickup <= 0 {
			p.State = "stopping"
		} else {
			o.State, o.phase = "pending", ""
			go func() {
				time.Sleep(f.opts.StopPickup)
				f.mu.Lock()
				defer f.mu.Unlock()
				o.State, o.phase = "running", "stop_guest"
				if p.State == "running" {
					p.State = "stopping"
				}
			}()
		}
		go func() {
			time.Sleep(f.opts.StopPickup + f.opts.StopDelay)
			f.mu.Lock()
			defer f.mu.Unlock()
			p.State = "running" // what stop snapshots from
			f.endStop(p, o, snapshot)
			o.phase = ""
			if p.OpID == o.id {
				p.OpID = ""
			}
		}()
		return opResult(w, o)
	}
	if p.State != "stopped" {
		f.endStop(p, o, snapshot)
	}
	return opResult(w, o)
}

func (f *Fake) findOp(u *userRec, projectID, opID string) (*project, *op, *apiError) {
	p, e := f.projectAny(u, projectID)
	if e != nil {
		return nil, nil, e
	}
	o, ok := f.ops[opID]
	if !ok || o.projectID != p.ID {
		return nil, nil, notFound("op")
	}
	return p, o, nil
}

func (f *Fake) getOp(w http.ResponseWriter, r *http.Request) *apiError {
	if r.URL.Query().Get("wait") != "" {
		return f.getOpWait(w, r) // dispatched without mu (ServeHTTP)
	}
	p, o, e := f.findOp(userFrom(r), r.PathValue("id"), r.PathValue("op_id"))
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, f.opView(p, o))
	return nil
}

// opView is the op as GET answers it. Callers hold mu.
func (f *Fake) opView(p *project, o *op) Op {
	v := o.Op
	if f.opts.NoLongPoll {
		return v
	}
	v.ProjectState = p.State
	v.Phase = o.phase
	v.Version = o.State + "." + o.phase + "." + p.State
	created := o.created
	v.CreatedAt = &created
	if o.State == "done" || o.State == "error" {
		end := created
		if o.finished != nil {
			end = *o.finished
		}
		v.FinishedAt = &end
	}
	return v
}

// getOpWait is the op read with ?wait (I-236): held until the op's
// version differs from ?seen (or from the first read), the op finishes,
// or the wait (capped at OpWaitMax) runs out. It takes mu per read.
func (f *Fake) getOpWait(w http.ResponseWriter, r *http.Request) *apiError {
	q := r.URL.Query()
	wait, err := time.ParseDuration(q.Get("wait"))
	if err != nil {
		n, nerr := strconv.Atoi(q.Get("wait"))
		if nerr != nil || n < 0 {
			return invalid("wait: a duration such as 20s")
		}
		wait = time.Duration(n) * time.Second
	}
	if wait < 0 {
		return invalid("wait: a duration such as 20s")
	}
	wait = min(wait, OpWaitMax)
	read := func() (Op, *apiError) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p, o, e := f.findOp(userFrom(r), r.PathValue("id"), r.PathValue("op_id"))
		if e != nil {
			return Op{}, e
		}
		return f.opView(p, o), nil
	}
	v, e := read()
	if e != nil {
		return e
	}
	if f.opts.NoLongPoll {
		writeJSON(w, http.StatusOK, v)
		return nil
	}
	base := q.Get("seen")
	if base == "" {
		base = v.Version
	}
	deadline := time.Now().Add(wait)
	for v.Version == base && v.State != "done" && v.State != "error" && time.Now().Before(deadline) {
		select {
		case <-r.Context().Done():
			return nil
		case <-time.After(100 * time.Millisecond): // the api re-reads every 100 ms
		}
		if v, e = read(); e != nil {
			return e
		}
	}
	w.Header().Set(LongPollHeader, "1")
	writeJSON(w, http.StatusOK, v)
	return nil
}

// opLog streams the canned build log as SSE. It runs outside mu (see
// ServeHTTP) and so takes it for the lookup only.
func (f *Fake) opLog(w http.ResponseWriter, r *http.Request) *apiError {
	since := 0
	if s := r.URL.Query().Get("since"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return invalid("since: must be a non-negative integer")
		}
		since = n
	}
	f.mu.Lock()
	_, o, e := f.findOp(userFrom(r), r.PathValue("id"), r.PathValue("op_id"))
	logLines := buildLines
	running := false
	if e == nil {
		if o.lines != nil {
			logLines = o.lines
		}
		running = o.State == "running" || o.State == "pending"
	}
	f.mu.Unlock()
	if e != nil {
		return e
	}
	if running {
		return f.streamRunningLog(w, o, logLines, since)
	}
	var frames []string
	for i, line := range logLines {
		seq := i + 1
		if seq <= since {
			continue
		}
		b, err := json.Marshal(map[string]any{"seq": seq, "line": line})
		if err != nil {
			return errf("internal", "encoding log line")
		}
		frames = append(frames, fmt.Sprintf("id: %d\ndata: %s\n\n", seq, b))
	}
	f.mu.Lock()
	final := o.State
	f.mu.Unlock()
	frames = append(frames, "event: done\ndata: {\"state\":\""+final+"\"}\n\n")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher) // httptest's recorder and server both flush; a nil flusher only delays delivery
	for _, fr := range frames {
		if _, err := fmt.Fprint(w, fr); err != nil {
			return nil // the client hung up mid-stream; headers are already out
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	return nil
}

func (f *Fake) resizeProject(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		VolumeBytes int64 `json:"volume_bytes"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if e := busyStopping(p); e != nil {
		return e
	}
	if body.VolumeBytes <= p.VolumeBytes {
		return invalid("volume_bytes: volumes only grow").withDetail(map[string]any{"volume_bytes": p.VolumeBytes})
	}
	if size, _ := f.ownedHostDisk(p.HostID); size > 0 && f.ownedHostProvider(p.HostID) != "mac" {
		// The api's ownedDiskBound (DECISIONS I-1992): 90 percent of the
		// pool, in whole GiB.
		if limit := size * 90 / 100 >> 30 << 30; body.VolumeBytes > limit {
			return invalid("you can grow %s's disk to at most %dG on your host %s, whose machines share a %d GB disk pool",
				p.Slug, limit>>30, f.ownedHostName(p.HostID), size>>30).withDetail(map[string]any{"reason": "host_disk", "max_volume_bytes": limit})
		}
	}
	if e := f.gate(userFrom(r), "", &diskAsk{volumeBytes: body.VolumeBytes}, p); e != nil {
		return e
	}
	if p.State == "running" && f.ownedHostProvider(p.HostID) == "mac" {
		// hostd on a Mac refuses a live grow before it changes anything:
		// Virtualization.framework cannot resize an attached disk
		// (DECISIONS I-1666, I-1688). The op fails with hostd's words,
		// which the api passes on as they are, and the disk keeps its size.
		o := f.newOp(p, "resize")
		o.State, o.Error = "error", MacLiveGrowRefusal
		return opResult(w, o)
	}
	o := f.newOp(p, "resize")
	p.VolumeBytes = body.VolumeBytes
	// The guest's growfs follows a resize, so its root filesystem grows too.
	p.RootSizeBytes = body.VolumeBytes - body.VolumeBytes/40
	f.event(p, "volume.resized", "", fmt.Sprintf("volume grown to %d bytes", body.VolumeBytes))
	return opResult(w, o)
}

func (f *Fake) projectRoute(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	out := map[string]string{"host_id": p.HostID, "guest_ip": p.GuestIP, "state": p.State}
	if p.HostID != "" {
		// The real api adds the host's name and state (api.md). A host
		// the account owns answers with the name its owner gave it, as
		// the project's own `host_name` does (I-1392).
		name := f.ownedHostName(p.HostID)
		if name == "" {
			name = FakeHostName
		}
		out["host_name"] = name
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// projectSamples is GET /projects/:id/samples (I-492): a deterministic
// hour of a busy machine while it runs, so the dashboard's charts have
// something to draw against the fake; none while it does not.
func (f *Fake) projectSamples(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	steps := map[string]int{"1h": 60, "24h": 300, "7d": 3600}
	win := r.URL.Query().Get("window")
	if win == "" {
		win = "1h"
	}
	step, ok := steps[win]
	if !ok {
		return errf("invalid", "window must be 1h, 24h or 7d")
	}
	// The real route answers from the same two functions
	// (internal/api/http/samples.go), so the fake cannot drift from the
	// class table the way its own copy of it did before I-784.
	vcpus := scheduler.ClassVCPUs(p.Class)
	mem := scheduler.ClassRAM(p.Class)
	used := mem * 45 / 100
	// A machine on a host of the account's own has no size: its figures
	// are the host's, and what it uses is the project's own (I-1632).
	for _, h := range f.ownedHosts {
		if h.ID == p.HostID && !h.oldHostd && h.MemBytes > 0 && h.VCPUs > 0 {
			vcpus, mem = float64(h.VCPUs), h.MemBytes
			switch {
			case p.VM != nil && p.VM.VCPUs > 0:
				// A Mac without the appliance: what the VM got (I-1692).
				vcpus, mem = float64(p.VM.VCPUs), p.VM.MemBytes
			case h.Arch == "aarch64":
				// Two vCPUs each on a Mac (I-1640, I-1654).
				vcpus = min(vcpus, 2)
			}
			if m := f.out(p).MemUsedBytes; m != nil {
				used = *m
			}
		}
	}
	points := []map[string]any{}
	procs := []map[string]any{}
	if p.State == "running" {
		end := time.Now().UTC().Truncate(time.Duration(step) * time.Second)
		for i := 59; i >= 0; i-- {
			busy := 0.15
			if i >= 10 && i < 25 {
				busy = 1 // a build that held every core for a quarter of the window
			}
			var pressure any = 0.01
			if busy == 1 {
				pressure = 0.62
			}
			points = append(points, map[string]any{
				"ts": end.Add(-time.Duration(i*step) * time.Second), "cpu": busy, "mem_used_bytes": used,
				"cpu_pressure": pressure, "host_cpu_wait": 0.02, "disk_used_bytes": int64(6200) << 20,
			})
		}
		procs = []map[string]any{
			{"comm": "cc1plus", "cpu_s": 2710.4, "rss_max_bytes": int64(410) << 20},
			{"comm": "node", "cpu_s": 640.2, "rss_max_bytes": int64(1200) << 20},
			{"comm": "claude", "cpu_s": 95.0, "rss_max_bytes": int64(380) << 20},
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": win, "step_s": step, "vcpus": vcpus, "memory_bytes": mem, "points": points, "procs": procs})
	return nil
}

// Config.

func (p *project) revision(id string) *Revision {
	for _, rev := range p.revisions {
		if rev.ID == id {
			return rev
		}
	}
	return nil
}

func (f *Fake) getConfig(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	rev := p.revision(p.ConfigRevisionID)
	if rev == nil {
		return errf("internal", "current revision missing")
	}
	out := map[string]any{"revision_id": rev.ID, "fragment": rev.Fragment, "base_version": rev.BaseVersion,
		"personal": rev.personalText, "personal_revision_id": nil, "personal_opt_out": p.PersonalOptOut}
	if len(rev.Menu) > 0 {
		out["menu"] = rev.Menu
	}
	if rev.AppliedAt != nil {
		out["applied_at"] = rev.AppliedAt
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// renderMenu turns a MenuSelection into the fragment the real api
// generates, with internal/menu's own validation and renderer.
func renderMenu(raw json.RawMessage) (string, *apiError) {
	var sel menu.Selection
	if err := json.Unmarshal(raw, &sel); err != nil {
		return "", invalid("menu: %v", err)
	}
	cat, err := menuCatalog()
	if err != nil {
		return "", errf("internal", "catalog: %v", err)
	}
	frag, err := cat.Render(sel)
	if err != nil {
		var me *menu.Error
		if errors.As(err, &me) {
			return "", invalid("%s", me.Message)
		}
		return "", errf("internal", "menu: %v", err)
	}
	return frag, nil
}

// fakeDefaultFragment is what a new project starts with in the real api
// (internal/api/http DefaultFragment), and the fake's first revision too.
const fakeDefaultFragment = "{ pkgs, ... }:\n{\n  home.packages = [ ];\n}\n"

func (f *Fake) putConfig(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Fragment *string         `json:"fragment"`
		Menu     json.RawMessage `json:"menu"`
		// BaseRevisionID is the revision the client last saw (I-1528).
		BaseRevisionID *string `json:"base_revision_id"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	hasMenu := len(body.Menu) > 0 && string(body.Menu) != "null"
	if (body.Fragment == nil) == !hasMenu {
		return invalid("exactly one of fragment or menu is required")
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State == "stopping" {
		// The api's refusal while a stop op is open.
		return errf("conflict", "%s is %s", p.Slug, p.State)
	}
	if body.BaseRevisionID != nil && *body.BaseRevisionID != p.ConfigRevisionID {
		// A stale tab (I-1528): another change landed since this
		// client read the configuration.
		return errf("menu_stale", "%s", MsgMenuStale).withDetail(map[string]any{"reason": "menu_stale", "current_revision_id": p.ConfigRevisionID})
	}
	if body.Fragment != nil && p.GuestRuntime == "erofs" {
		// An erofs machine takes a menu only (I-1462).
		return errf("nix_config_retired", "%s", MsgNixConfigRetired).withDetail(map[string]any{"reason": "nix_config_retired"})
	}
	if p.OpID != "" {
		// An op is open on the project: the api's Enqueue refuses a
		// second one (409 conflict), after the checks above.
		return errf("conflict", "a build is in progress")
	}
	if p.GuestRuntime == "erofs" {
		return f.putMenuErofs(w, p, body.Menu)
	}
	var fragment string
	var menuRaw json.RawMessage
	if body.Fragment != nil {
		if len(*body.Fragment) > maxFragmentBytes {
			return invalid("fragment: larger than 256 KB").withDetail(map[string]any{"max_bytes": maxFragmentBytes})
		}
		fragment = *body.Fragment
	} else {
		// The api's takeover rule: a hand-written fragment turns the menu off.
		if cur := p.revision(p.ConfigRevisionID); cur != nil && len(cur.Menu) == 0 && strings.TrimSpace(cur.Fragment) != "" &&
			!menu.IsGenerated(cur.Fragment) && strings.TrimSpace(cur.Fragment) != strings.TrimSpace(fakeDefaultFragment) {
			return errf("conflict", "project uses a custom fragment; use fragment mode or reset")
		}
		rendered, e := renderMenu(body.Menu)
		if e != nil {
			return e
		}
		fragment, menuRaw = rendered, body.Menu
	}
	now := f.now()
	o := f.newOp(p, "config")
	defer f.delayConfig(p, o, "build")
	// A canned eval failure, for the dashboard and CLI to exercise the
	// error path (08-dashboard.md §7, nix-build-contract.md "What the user
	// reads" — the exact first canonical message) without a real Nix
	// evaluation. A failed build changes nothing: the previous revision
	// stays applied.
	if strings.Contains(fragment, forceEvalErrorMarker) {
		msg := "config error: syntax error at fragment.nix:1:32, unexpected ';'"
		rev := &Revision{ID: f.nextID(), CreatedAt: now, Status: "failed", Error: msg, Fragment: fragment, Menu: menuRaw, BaseVersion: baseVersion}
		p.revisions = append(p.revisions, rev)
		o.State, o.Error = "error", msg
		f.event(p, "config.failed", "", "revision failed: "+msg)
		writeJSON(w, http.StatusAccepted, map[string]string{"revision_id": rev.ID, "op_id": o.id})
		return nil
	}
	rev := &Revision{ID: f.nextID(), CreatedAt: now, Status: "applied", Fragment: fragment, Menu: menuRaw, BaseVersion: baseVersion, AppliedAt: &now}
	p.revisions = append(p.revisions, rev)
	p.ConfigRevisionID = rev.ID
	f.event(p, "config.applied", "", "revision applied")
	writeJSON(w, http.StatusAccepted, map[string]string{"revision_id": rev.ID, "op_id": o.id})
	return nil
}

func (f *Fake) listRevisions(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	// Newest first, as store.ListRevisions orders them (created_at desc).
	out := []Revision{}
	for i := len(p.revisions) - 1; i >= 0; i-- {
		out = append(out, *p.revisions[i])
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) applyRevision(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	rev := p.revision(r.PathValue("rev"))
	if rev == nil {
		return notFound("revision")
	}
	if rev.Status != "applied" {
		return invalid("revision: only a successful revision can be re-applied").withDetail(map[string]any{"status": rev.Status})
	}
	now := f.now()
	rev.AppliedAt = &now
	p.ConfigRevisionID = rev.ID
	o := f.newOp(p, "apply")
	f.event(p, "config.applied", "", "revision re-applied")
	return opResult(w, o)
}

func (f *Fake) getCatalog(w http.ResponseWriter, r *http.Request) *apiError {
	cat, err := menuCatalog()
	if err != nil {
		return errf("internal", "catalog: %v", err)
	}
	writeJSON(w, http.StatusOK, cat.Public())
	return nil
}

// Certificates.

func (f *Fake) issueCert(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		PublicKey  string   `json:"public_key"`
		ProjectIDs []string `json:"project_ids"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if !strings.HasPrefix(body.PublicKey, "ssh-") {
		return invalid("public_key: must be an OpenSSH public key")
	}
	if len(body.ProjectIDs) == 0 {
		return invalid("project_ids: at least one project is required")
	}
	u := userFrom(r)
	for _, id := range body.ProjectIDs {
		if _, e := f.project(u, id); e != nil {
			return e
		}
	}
	f.serial++
	c := &cert{serial: f.serial, owner: u.ID, projectIDs: body.ProjectIDs, expiresAt: f.now().Add(sshca.UserCertTTL)}
	f.certs[c.serial] = c
	line := fmt.Sprintf("ssh-ed25519-cert-v01@openssh.com AAAA...fake serial %d", c.serial)
	if f.opts.CA != nil {
		pub, err := sshca.ParsePublicKey(body.PublicKey)
		if err != nil {
			return invalid("public_key: %v", err)
		}
		signed, err := f.opts.CA.User.SignUser(sshca.UserCert{PublicKey: pub, KeyID: u.ID + ":" + u.Handle, Principals: body.ProjectIDs,
			Serial: c.serial, ValidAfter: f.now().Add(-time.Minute), ValidBefore: c.expiresAt})
		if err != nil {
			return errf("internal", "signing: %v", err)
		}
		line = sshca.Marshal(signed)
	}
	gwHost, gwPort := "127.0.0.1", FakeGatewayPort
	if f.opts.GatewayHost != "" {
		gwHost = f.opts.GatewayHost
	}
	if f.opts.GatewayPort != 0 {
		gwPort = f.opts.GatewayPort
	}
	resp := map[string]any{
		"certificate": line,
		"serial":      c.serial,
		"expires_at":  c.expiresAt,
		"gateway":     map[string]any{"host": gwHost, "port": gwPort, "host_ca_pub": f.hostCAPub()},
	}
	localHosts := map[string][]string{}
	for _, pid := range body.ProjectIDs {
		p := f.projects[pid]
		if p == nil || p.HostID == "" {
			continue
		}
		for _, h := range f.ownedHosts {
			if h.ID == p.HostID && len(h.localAddrs) > 0 {
				localHosts[h.ID] = append([]string(nil), h.localAddrs...)
			}
		}
	}
	if len(localHosts) > 0 {
		resp["local_hosts"] = localHosts
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

// hostCAPub and userCAPub are the CA lines: the test CA's when one is
// configured, placeholders otherwise.
func (f *Fake) hostCAPub() string {
	if f.opts.CA != nil {
		return f.opts.CA.Host.PublicLine()
	}
	return hostCAPub
}

func (f *Fake) userCAPub() string {
	if f.opts.CA != nil {
		return f.opts.CA.User.PublicLine()
	}
	return userCAPub
}

func (f *Fake) revokeCerts(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Serial *uint64 `json:"serial"`
		All    bool    `json:"all"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if (body.Serial == nil) == !body.All {
		return invalid("exactly one of serial or all is required")
	}
	u := userFrom(r)
	revoked := []uint64{}
	revoke := func(c *cert) {
		if !c.revoked {
			c.revoked = true
			f.revoked = append(f.revoked, revocation{serial: c.serial, at: f.now()})
		}
		revoked = append(revoked, c.serial)
	}
	if body.All {
		serials := make([]uint64, 0, len(f.certs))
		for s, c := range f.certs {
			if c.owner == u.ID {
				serials = append(serials, s)
			}
		}
		sort.Slice(serials, func(i, j int) bool { return serials[i] < serials[j] })
		for _, s := range serials {
			revoke(f.certs[s])
		}
	} else {
		c, ok := f.certs[*body.Serial]
		if !ok || c.owner != u.ID {
			return notFound("certificate")
		}
		revoke(c)
	}
	// The count, as the api answers it (internal/api/http/certs.go,
	// api.md "Certificates"); the serials are in GET /internal/revoked.
	writeJSON(w, http.StatusOK, map[string]any{"revoked": len(revoked)})
	return nil
}

// Secrets.

func (f *Fake) listSecrets(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	out := []SecretMeta{}
	for _, s := range p.secrets {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
	return nil
}

// secretBody reads and checks a PUT of a secret, a project's or the
// account's: the same names and the same 64 KB.
func secretBody(r *http.Request) (string, *apiError) {
	var body struct {
		Value string `json:"value"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return "", e
	}
	name := r.PathValue("name")
	if reservedSecretNames[name] {
		return "", invalid("name: %q is reserved for the guest's sshd material", name)
	}
	if !secretNameRe.MatchString(name) {
		return "", invalid("name: must match [A-Z][A-Z0-9_]{0,63}")
	}
	if name == "BASH_ENV" || name == "ENV" || name == "REPOSE_ENV_GEN" {
		return "", invalid("name: %q is reserved: the machine uses it to keep each command's secrets current", name)
	}
	raw, err := base64.StdEncoding.DecodeString(body.Value)
	if err != nil {
		return "", invalid("value: must be base64")
	}
	if len(raw) > maxSecretBytes {
		return "", invalid("value: larger than 64 KB decoded").withDetail(map[string]any{"max_bytes": maxSecretBytes})
	}
	return name, nil
}

func (f *Fake) putSecret(w http.ResponseWriter, r *http.Request) *apiError {
	name, e := secretBody(r)
	if e != nil {
		return e
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	now := f.now()
	if s, ok := p.secrets[name]; ok {
		s.UpdatedAt = now
	} else {
		p.secrets[name] = &SecretMeta{Name: name, CreatedAt: now, UpdatedAt: now}
	}
	f.event(p, "secret.updated", "", "secret "+name+" set")
	writeJSON(w, http.StatusOK, p.secrets[name])
	return nil
}

func (f *Fake) deleteSecret(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	name := r.PathValue("name")
	if _, ok := p.secrets[name]; !ok {
		return notFound("secret")
	}
	delete(p.secrets, name)
	f.event(p, "secret.deleted", "", "secret "+name+" removed")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Account secrets (I-697): for every project of the account; a project's
// own secret of the same name wins, and the PUT names those projects.

func (f *Fake) listAccountSecrets(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	out := []SecretMeta{}
	for _, s := range u.secrets {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) putAccountSecret(w http.ResponseWriter, r *http.Request) *apiError {
	name, e := secretBody(r)
	if e != nil {
		return e
	}
	u := userFrom(r)
	now := f.now()
	if u.secrets == nil {
		u.secrets = map[string]*SecretMeta{}
	}
	if s, ok := u.secrets[name]; ok {
		s.UpdatedAt = now
	} else {
		u.secrets[name] = &SecretMeta{Name: name, CreatedAt: now, UpdatedAt: now}
	}
	pushed, overridden := 0, []string{}
	for _, p := range f.ownedProjects(u) {
		switch {
		case p.secrets[name] != nil:
			overridden = append(overridden, p.Slug)
		case p.State == "running":
			pushed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "pushed": pushed, "overridden_by": overridden})
	return nil
}

func (f *Fake) deleteAccountSecret(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	name := r.PathValue("name")
	if _, ok := u.secrets[name]; !ok {
		return notFound("secret")
	}
	delete(u.secrets, name)
	if name == "GH_TOKEN" {
		// The expiry the account held was this token's (I-1342).
		u.GhTokenExpiresAt = nil
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Snapshots.

// listAllSnapshots is GET /v1/snapshots: every live snapshot of the
// account, newest first, each naming its project, destroyed projects
// included (I-904).
func (f *Fake) listAllSnapshots(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	type row struct {
		Snapshot
		ProjectID        string `json:"project_id"`
		Project          string `json:"project"`
		ProjectDestroyed bool   `json:"project_destroyed"`
	}
	out := []row{}
	for _, p := range f.projects {
		if p.owner != u.ID {
			continue
		}
		for _, s := range p.snapshots {
			out = append(out, row{Snapshot: *s, ProjectID: p.ID, Project: p.Slug, ProjectDestroyed: p.destroyed})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) listSnapshots(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.projectAny(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	out := []Snapshot{}
	for _, s := range p.snapshots {
		out = append(out, *s)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) createSnapshot(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if e := busyStopping(p); e != nil {
		return e
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	reason := "manual"
	if body.Reason == "fork" {
		reason = "fork" // a fork's own, gone a day later (I-703)
	}
	o := f.newOp(p, "snapshot")
	s := f.snapshot(p, reason)
	if reason == "fork" {
		exp := s.CreatedAt.Add(24 * time.Hour)
		s.ExpiresAt = &exp
	}
	o.Result = map[string]any{"snapshot_id": s.ID}
	return opResult(w, o)
}

// forkRemoved is POST /projects/:id/fork: `repose fork` was removed and
// the route answers the api's refusal for one release (I-1082).
func (f *Fake) forkRemoved(w http.ResponseWriter, r *http.Request) *apiError {
	return invalid("repose fork was removed; `repose run --worktree -p PROMPT` runs another agent on its own branch on the same machine").
		withDetail(map[string]any{"reason": "fork_removed"})
}

func (f *Fake) restoreSnapshot(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		AsNewProject string `json:"as_new_project"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	// A token bound to one project makes no other, as the api refuses
	// (DECISIONS I-1828).
	if t := tokenFrom(r); t != nil && t.Project != nil && body.AsNewProject != "" {
		return errf("forbidden", "this token is for one project; a copy is a new project").withDetail(map[string]any{"reason": "token_project", "project_id": t.Project.ID})
	}
	u := userFrom(r)
	p, e := f.projectAny(u, r.PathValue("id"))
	if e != nil {
		return e
	}
	var snap *Snapshot
	for _, s := range p.snapshots {
		if s.ID == r.PathValue("sid") {
			snap = s
		}
	}
	if snap == nil {
		return notFound("snapshot")
	}
	if e := snapshotGone(snap); e != nil {
		return e
	}
	if body.AsNewProject != "" {
		np, e := f.restoreAsNew(u, p, snap, body.AsNewProject)
		if e != nil {
			return e
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"op_id": f.newOp(np, "restore").id, "project_id": np.ID, "not_restored": notRestored(p)})
		return nil
	}
	if p.State != "stopped" {
		return invalid("restore in place requires the project to be stopped").withDetail(map[string]any{"state": p.State})
	}
	o := f.newOp(p, "restore")
	f.event(p, "volume.restored", "", "volume replaced from snapshot "+snap.ID)
	return opResult(w, o)
}

// projectCap refuses n more projects past the account's cap, running or
// stopped (I-569), as the api's projectLimitError does. A project being
// destroyed no longer counts (I-300); its name stays taken until the
// destroy ends.
func (f *Fake) projectCap(u *userRec, n int) *apiError {
	limit := f.meOf(u).Limits.Projects
	if limit <= 0 {
		return nil
	}
	have := 0
	for _, q := range f.userProjects(u) {
		if q.State != "destroying" {
			have++
		}
	}
	if have+n <= limit {
		return nil
	}
	detail := map[string]any{"reason": "project_limit", "limit": limit, "projects": have}
	if n <= 1 {
		return invalid("you have %d of the %d projects an account can have, running or stopped; destroy one first", have, limit).withDetail(detail)
	}
	detail["requested"] = n
	return invalid("you have %d of the %d projects an account can have, running or stopped, and %d more would make %d; destroy some first", have, limit, n, have+n).withDetail(detail)
}

// restoreAsNew is the as-new restore: a new project from p's class and,
// when no live project has it, p's remote (I-167).
func (f *Fake) restoreAsNew(u *userRec, p *project, snap *Snapshot, name string) (*project, *apiError) {
	remote := p.RemoteURL
	for _, q := range f.userProjects(u) {
		if remote != "" && q.RemoteURL == remote {
			remote = ""
		}
		if q.Slug == slugOf(name) {
			return nil, errf("conflict", "a project named %s already exists; pick another name for the restored one", slugOf(name)).withDetail(map[string]any{"reason": "name_taken", "name": slugOf(name)})
		}
	}
	// A copy of a machine on a host the account owns counts nothing
	// against the plan (I-1704).
	np, e := f.createGated(u, name, remote, p.Class, p.Class, f.onOwnedHost(p))
	if e != nil {
		return nil, e
	}
	f.copyMultiplexer(p, np)
	copyHeld(p, np)
	// A snapshot is readable only on the host it was taken on, so a copy
	// of one taken on a host of the account's own comes back there, as
	// the api places it (review-cli R1, d2-core's TestRestoreAsNewGoesWhereTheSnapshotIs).
	src := p.HostID
	if src == "" {
		src = p.goneHostID
	}
	for _, h := range f.ownedHosts {
		if h.ID == src {
			np.HostID = src
		}
	}
	// The volume's layout is the runtime's, so a copy keeps it, as the
	// api's insertRestored does (I-1462).
	np.GuestRuntime = p.GuestRuntime
	if np.GuestRuntime == "" {
		np.GuestRuntime = "nix"
	}
	f.event(np, "volume.restored", "", "restored from snapshot "+snap.ID+" of "+p.Name)
	return np, nil
}

// copyHeld starts a restored copy at what its source holds,
// as the api's insertRestored does (DECISIONS I-585).
func copyHeld(src, np *project) {
	if src.DiskUsedBytes > 0 {
		np.DiskUsedBytes = src.DiskUsedBytes
	}
}

// restorable is p's newest snapshot that has not expired, or nil.
func (f *Fake) restorable(p *project) *Snapshot {
	var best *Snapshot
	for _, s := range p.snapshots {
		if s.ExpiresAt != nil && !s.ExpiresAt.After(f.now()) {
			continue
		}
		if best == nil || !s.CreatedAt.Before(best.CreatedAt) {
			best = s
		}
	}
	return best
}

// listDestroyed is GET /projects/destroyed (I-167).
// snapshotGone is the api's refusal of a snapshot that went with its
// host (I-1542), before anything is created.
func snapshotGone(s *Snapshot) *apiError {
	if s.GoneWithHost == nil {
		return nil
	}
	return errf("conflict", "That snapshot was kept on your host %s, which was removed, so it is gone; repose had no copy", *s.GoneWithHost).
		withDetail(map[string]any{"reason": "snapshot_gone", "host": *s.GoneWithHost})
}

func (f *Fake) listDestroyed(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	live := map[string]bool{}
	for _, p := range f.userProjects(u) {
		live[p.Slug] = true
	}
	out := []DestroyedProject{}
	for _, p := range f.projects {
		if p.owner != u.ID || !p.destroyed {
			continue
		}
		s := f.restorable(p)
		if s == nil {
			continue
		}
		until := s.ExpiresAt
		if s.GoneWithHost != nil {
			until = nil // gone with its host (I-1542): listed, never restorable
		}
		out = append(out, DestroyedProject{ID: p.ID, Name: p.Name, Slug: p.Slug, Class: p.Class, RemoteURL: p.RemoteURL,
			VolumeBytes: p.VolumeBytes, DestroyedAt: p.destroyedAt, NameFree: !live[p.Slug], RestorableUntil: until, GoneWithHost: s.GoneWithHost, Snapshot: *s, Sized: !p.goneUnsized})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DestroyedAt.Equal(out[j].DestroyedAt) {
			return out[i].DestroyedAt.After(out[j].DestroyedAt)
		}
		return out[i].ID > out[j].ID
	})
	// limit (default 100) and before page as the api does (I-420).
	if b := r.URL.Query().Get("before"); b != "" {
		i := slices.IndexFunc(out, func(d DestroyedProject) bool { return d.ID == b })
		if i < 0 {
			out = []DestroyedProject{}
		} else {
			out = out[i+1:]
		}
	}
	limit := 100
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n >= 1 && n <= 200 {
		limit = n
	}
	if len(out) > limit {
		out = out[:limit]
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// restoreByName is POST /projects/restore (I-167).
func (f *Fake) restoreByName(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Slug       string  `json:"slug"`
		ProjectID  string  `json:"project_id"`
		SnapshotID string  `json:"snapshot_id"`
		Name       *string `json:"name"`
		Start      *bool   `json:"start"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	u := userFrom(r)
	if body.Slug == "" && body.ProjectID == "" && body.SnapshotID == "" {
		return invalid("name the project (slug or project_id) or the snapshot (snapshot_id) to restore")
	}
	var src *project
	var snap *Snapshot
	switch {
	case body.SnapshotID != "":
		for _, p := range f.projects {
			for _, s := range p.snapshots {
				if s.ID == body.SnapshotID && p.owner == u.ID && (s.ExpiresAt == nil || s.ExpiresAt.After(f.now())) {
					src, snap = p, s
				}
			}
		}
		if src == nil || (body.Slug != "" && slugOf(body.Slug) != src.Slug) || (body.ProjectID != "" && body.ProjectID != src.ID) {
			return errf("not_found", "that snapshot does not exist or has expired")
		}
	default:
		var cands []*project
		for _, p := range f.projects {
			if p.owner != u.ID || (body.ProjectID != "" && p.ID != body.ProjectID) || (body.ProjectID == "" && p.Slug != slugOf(body.Slug)) {
				continue
			}
			if !p.destroyed && body.ProjectID == "" {
				if p.State == "destroying" {
					return errf("conflict", "%s is still being destroyed; its final snapshot is not taken yet. Try again in a few seconds", p.Slug).withDetail(map[string]any{"reason": "destroying"})
				}
				cands = []*project{p} // a live project with the name is the one meant
				break
			}
			cands = append(cands, p)
		}
		if len(cands) == 0 {
			return errf("not_found", "you have no project called %s", slugOf(body.Slug))
		}
		for _, p := range cands {
			if s := f.restorable(p); s != nil && (snap == nil || s.CreatedAt.After(snap.CreatedAt)) {
				src, snap = p, s
			}
		}
		if snap == nil {
			return errf("not_found", "%s has no snapshot left to restore", cands[0].Slug).withDetail(map[string]any{"reason": "no_snapshot"})
		}
	}
	if e := snapshotGone(snap); e != nil {
		return e
	}
	name := src.Name
	if body.Name != nil {
		name = *body.Name
	}
	np, e := f.restoreAsNew(u, src, snap, name)
	if e != nil {
		return e
	}
	o := f.newOp(np, "restore")
	writeJSON(w, http.StatusAccepted, map[string]any{"op_id": o.id, "project_id": np.ID, "name": np.Name, "slug": np.Slug,
		"snapshot_id": snap.ID, "snapshot_created_at": snap.CreatedAt, "snapshot_bytes": snap.Bytes, "from_project_id": src.ID,
		"not_restored": notRestored(src)})
	return nil
}

// Events and logs.

// eventKindRe is one kind in kind= on events, as on the api (I-662).
var eventKindRe = regexp.MustCompile(`^[a-z_.]{1,64}$`)

func (f *Fake) listEvents(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.projectAny(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	q := r.URL.Query()
	// since is RFC 3339 or absent, as on the api; anything else is
	// invalid (DECISIONS I-609).
	var sinceTS time.Time
	if s := q.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return invalid("since must be an RFC 3339 time, such as 2026-10-01T00:00:00Z")
		}
		sinceTS = t
	}
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return invalid("limit must be 1 to 200")
		}
		limit = n
	}
	var kinds []string
	if v := q.Get("kind"); v != "" {
		for _, k := range strings.Split(v, ",") {
			if !eventKindRe.MatchString(k) {
				return invalid("kind must be event kinds separated by commas, such as error,needs_input")
			}
			kinds = append(kinds, k)
		}
	}
	before, after := q.Get("before"), q.Get("after")
	if before != "" && after != "" {
		return invalid("before and after cannot be used together")
	}
	// Every event of the kinds asked for, newest first by (ts, id), as
	// the api orders them; the count header is their number (I-662).
	all := []Event{}
	for _, ev := range p.events {
		if len(kinds) > 0 && !slices.Contains(kinds, ev.Kind) {
			continue
		}
		e := *ev
		if e.Source == "" {
			// The api's own notices name no agent; a machine's do.
			e.Source = map[bool]string{true: "api", false: "host"}[e.Agent == ""]
		}
		all = append(all, e)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].TS.Equal(all[j].TS) {
			return all[i].TS.After(all[j].TS)
		}
		return all[i].ID > all[j].ID
	})
	var out []Event
	switch {
	case before != "":
		// The page older than before, ignoring since (I-414). An id that
		// is not one of these events gives nothing.
		if i := slices.IndexFunc(all, func(ev Event) bool { return ev.ID == before }); i >= 0 {
			out = all[i+1:]
		}
	case after != "":
		// The limit events newer than after and nearest to it, still
		// newest first (I-662).
		if i := slices.IndexFunc(all, func(ev Event) bool { return ev.ID == after }); i >= 0 {
			out = all[max(0, i-limit):i]
		}
	default:
		for _, ev := range all {
			if !sinceTS.IsZero() && !ev.TS.After(sinceTS) {
				continue
			}
			out = append(out, ev)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []Event{}
	}
	w.Header().Set("Repose-Event-Count", strconv.Itoa(len(all)))
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) projectLogs(w http.ResponseWriter, r *http.Request) *apiError {
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "console"
	}
	if kind != "console" && kind != "build" && kind != "ops" {
		return invalid("kind: must be console, build or ops")
	}
	var since time.Time
	if s := r.URL.Query().Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return invalid("since must be an RFC 3339 time, such as 2026-10-01T00:00:00Z")
		}
		since = t
	}
	p, e := f.projectAny(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	var lines []map[string]any
	ts := f.now()
	switch kind {
	case "console":
		// What hostd kept of boots that failed (DECISIONS I-592); a
		// project that booted cleanly has none.
		for _, l := range f.console[p.ID] {
			lines = append(lines, map[string]any{"ts": ts, "kind": kind, "line": l})
		}
	case "build":
		for i, l := range buildLines {
			lines = append(lines, map[string]any{"ts": ts, "kind": kind, "seq": i + 1, "line": l})
		}
	case "ops":
		// The api's shape (internal/api/http opsLogLine): one line per
		// op, oldest first, with its kind, state, duration and error. This
		// sent {kind: "ops", line} until I-609, which the CLI printed and
		// the api never sent.
		var ops []*op
		for _, o := range f.ops {
			if o.projectID == p.ID && !o.created.Before(since) {
				ops = append(ops, o)
			}
		}
		sort.SliceStable(ops, func(i, j int) bool {
			if !ops[i].created.Equal(ops[j].created) {
				return ops[i].created.Before(ops[j].created)
			}
			return ops[i].id < ops[j].id
		})
		for _, o := range ops {
			l := map[string]any{"ts": o.created, "op_id": o.id, "kind": o.kind, "state": o.State, "finished_at": nil}
			if o.State == "done" || o.State == "error" {
				l["finished_at"], l["duration_ms"] = o.created, 0
			}
			if o.Error != "" {
				l["error"] = map[string]any{"code": "failed", "message": o.Error}
			}
			lines = append(lines, l)
		}
	}
	if kind != "ops" && !since.IsZero() {
		kept := lines[:0]
		for _, l := range lines {
			if ts, _ := l["ts"].(time.Time); ts.After(since) {
				kept = append(kept, l)
			}
		}
		lines = kept
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return nil // the client hung up; headers are already out
		}
	}
	return nil
}

// Usage and billing.

func (f *Fake) getUsage(w http.ResponseWriter, r *http.Request) *apiError {
	for _, k := range []string{"from", "to"} {
		if v := r.URL.Query().Get(k); v != "" {
			if _, err := time.Parse("2006-01-02", v); err != nil {
				return invalid("%s: must be YYYY-MM-DD", k)
			}
		}
	}
	writeJSON(w, http.StatusOK, []UsageRow{})
	return nil
}

// Internal (gateway).

func (f *Fake) internalRoute(w http.ResponseWriter, r *http.Request) *apiError {
	// The project_id form is what a webhook delivery reads (DECISIONS
	// I-1110): it knows the project the URL names and no login. The
	// answer is the same body, with the login in it, because the guest's
	// host certificate is issued for <slug>.<handle> and the dial still
	// has to check it.
	if pid := r.URL.Query().Get("project_id"); pid != "" {
		p, ok := f.projects[pid]
		if !ok || p.destroyed {
			return notFound("project")
		}
		u := f.users[p.owner]
		writeJSON(w, http.StatusOK, map[string]any{
			"project_id": p.ID, "login": p.Slug + "." + u.Handle, "guest_ip": p.GuestIP, "state": p.State,
			"principals": []string{p.ID}, "host_unreachable": p.HostUnreachable,
			"resting":       p.State == "running" && p.Resting != nil,
			"host_owner_id": nilIfEmpty(p.hostOwner), "user_id": p.owner,
		})
		return nil
	}
	login := r.URL.Query().Get("login")
	i := strings.LastIndex(login, ".")
	if i <= 0 || i == len(login)-1 {
		return invalid("login: must be <slug>.<handle>")
	}
	slug, handle := login[:i], login[i+1:]
	for _, p := range f.projects {
		if p.destroyed || p.Slug != slug {
			continue
		}
		u, ok := f.users[p.owner]
		if !ok || u.Handle != handle {
			continue
		}
		writeJSON(w, http.StatusOK, map[string]any{
			// host_unreachable was missing here while the real api has
			// always sent it (internal/api/http/internal.go), so no
			// gateway test could tell an unreachable host from a project
			// with no address — the two the gateway collapsed into one
			// banner until I-721. `resting` (I-818) is here for the same
			// reason: it is what makes the gateway ask for a wake, and a
			// fake that left it out would make the whole wake untestable.
			"project_id": p.ID, "login": login, "guest_ip": p.GuestIP, "state": p.State, "principals": []string{p.ID},
			"host_unreachable": p.HostUnreachable, "resting": p.State == "running" && p.Resting != nil,
			"host_owner_id": nilIfEmpty(p.hostOwner), "user_id": p.owner,
		})
		return nil
	}
	return notFound("login")
}

// internalWake is POST /internal/wake: the gateway holds its dial on this
// call while the machine resumes (DECISIONS I-818). The fake wakes at
// once and answers whether the machine was resting, which is what the
// real api's answer says.
func (f *Fake) internalWake(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		ProjectID string `json:"project_id"`
		Reason    string `json:"reason"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	p, ok := f.projects[body.ProjectID]
	if !ok || p.destroyed {
		return notFound("project")
	}
	f.wakes++
	if e := f.thawGate(p); e != nil {
		return e
	}
	if d := f.wakeDelay; d > 0 {
		// Under f.mu (ServeHTTP), as the real wake holds the request.
		f.mu.Unlock()
		time.Sleep(d)
		f.mu.Lock()
	}
	if f.wakeFails {
		return errf("internal", "%s did not wake", p.Slug)
	}
	if f.wakeWaits != "" && p.Resting != nil {
		return errf("conflict", "%s", f.wakeWaits)
	}
	was := p.State == "running" && p.Resting != nil
	p.Resting = nil
	writeJSON(w, http.StatusOK, map[string]any{"was_resting": was, "wake_ms": 40})
	return nil
}

// SetNoFreeze disables freezing in the fake api so tests can exercise
// non-freezable hosts falling back to stop.
func (f *Fake) SetNoFreeze(off bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noFreeze = off
}

// SetFreezeRefuse makes freeze/swap-freeze refuse with why.
func (f *Fake) SetFreezeRefuse(why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freezeRefuse = why
}

// SetWakeHostBusy makes wakes of frozen machines answer 503 host_busy.
func (f *Fake) SetWakeHostBusy(busy bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakeHostBusy = busy
}

func (f *Fake) freezeOne(p *project, swap bool) (bool, *apiError) {
	reason := "freeze_failed"
	if swap {
		reason = "swap_freeze_failed"
	}
	if p.State != "running" {
		return false, errf("conflict", "could not freeze %s: it is %s", p.Slug, p.State).
			withDetail(map[string]any{"reason": reason, "project_id": p.ID, "slug": p.Slug, "why_not": "not_running"})
	}
	if frozen(p) {
		return true, nil
	}
	if f.noFreeze {
		return false, errf("conflict", "could not freeze %s: this host cannot freeze machines", p.Slug).
			withDetail(map[string]any{"reason": reason, "project_id": p.ID, "slug": p.Slug, "why_not": "no_key"})
	}
	if f.freezeRefuse != "" {
		return false, errf("conflict", "could not freeze %s: %s", p.Slug, f.freezeRefuse).
			withDetail(map[string]any{"reason": reason, "project_id": p.ID, "slug": p.Slug, "why_not": f.freezeRefuse})
	}
	since := f.now()
	if p.Resting != nil && !p.Resting.Since.IsZero() {
		since = p.Resting.Since
	}
	p.Resting = &Resting{Since: since, Tier: "frozen"}
	return false, nil
}

func (f *Fake) swapFreezeProjects(u *userRec, targetID, single string, multi []string) ([]string, *apiError) {
	raw := make([]string, 0, len(multi)+1)
	if strings.TrimSpace(single) != "" {
		raw = append(raw, strings.TrimSpace(single))
	}
	for _, s := range multi {
		if t := strings.TrimSpace(s); t != "" {
			raw = append(raw, t)
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var victims []*project
	for _, id := range raw {
		if seen[id] {
			continue
		}
		seen[id] = true
		if targetID != "" && id == targetID {
			return nil, invalid("cannot freeze the target machine being opened")
		}
		vp, e := f.project(u, id)
		if e != nil {
			return nil, e
		}
		victims = append(victims, vp)
	}
	var swapped []string
	for _, vp := range victims {
		if _, e := f.freezeOne(vp, true); e != nil {
			return nil, e
		}
		swapped = append(swapped, vp.ID)
	}
	return swapped, nil
}

func (f *Fake) freezeProject(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	already, e := f.freezeOne(p, false)
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, map[string]any{"frozen": true, "already_frozen": already})
	return nil
}

// wakeProject is POST /projects/:id/wake (DECISIONS I-1682, I-2581), the CLI's
// early wake of a resting machine: as the api's, a machine that is not
// resting answers was_resting false, and another user's is not found.
func (f *Fake) wakeProject(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	var body struct {
		SwapFreezeProjectID  string   `json:"swap_freeze_project_id"`
		SwapFreezeProjectIDs []string `json:"swap_freeze_project_ids"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	f.userWakes++
	var swapped []string
	if p.State == "running" && p.Resting != nil && (body.SwapFreezeProjectID != "" || len(body.SwapFreezeProjectIDs) > 0) {
		swapped, e = f.swapFreezeProjects(userFrom(r), p.ID, body.SwapFreezeProjectID, body.SwapFreezeProjectIDs)
		if e != nil {
			return e
		}
	}
	if e := f.thawGate(p); e != nil {
		return e
	}
	was := p.State == "running" && p.Resting != nil
	if was && f.wakeHostBusy {
		if p.Resting != nil {
			p.Resting.Tier = "frozen"
		}
		w.Header().Set("Retry-After", "30")
		return errf("host_busy", "%s could not thaw right now because its host is busy; try again shortly", p.Slug).
			withDetail(map[string]any{"reason": "host_busy", "retry_after_s": 30})
	}
	if was && f.wakeFails {
		return errf("unavailable", "%s did not wake", p.Slug)
	}
	p.Resting = nil
	out := map[string]any{"was_resting": was, "wake_ms": 40}
	if len(swapped) > 0 {
		out["swapped_project_ids"] = swapped
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// UserWakes is how many POST /projects/:id/wake the fake has answered.
func (f *Fake) UserWakes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.userWakes
}

func (f *Fake) internalRevoked(w http.ResponseWriter, r *http.Request) *apiError {
	var since time.Time
	if s := r.URL.Query().Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return invalid("since: must be RFC 3339")
		}
		since = t
	}
	out := []uint64{}
	for _, rv := range f.revoked {
		if !rv.at.Before(since) {
			out = append(out, rv.serial)
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (f *Fake) internalCA(w http.ResponseWriter, r *http.Request) *apiError {
	writeJSON(w, http.StatusOK, map[string]string{"user_ca_pub": f.userCAPub(), "host_ca_pub": f.hostCAPub()})
	return nil
}

func (f *Fake) internalSessions(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		ProjectID  string `json:"project_id"`
		Event      string `json:"event"`
		CertSerial uint64 `json:"cert_serial"`
		SessionID  string `json:"session_id"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.Event != "opened" && body.Event != "closed" {
		return invalid("event: must be opened or closed")
	}
	p, ok := f.projects[body.ProjectID]
	if !ok || p.destroyed {
		return notFound("project")
	}
	f.sessions = append(f.sessions, SessionReport{ProjectID: body.ProjectID, Event: body.Event, CertSerial: body.CertSerial, SessionID: body.SessionID})
	if p.Signals == nil {
		p.Signals = &Signals{Agents: []AgentSignal{}, GuestdOK: true}
	}
	if body.Event == "opened" {
		p.Signals.SSHSessions++
	} else if p.Signals.SSHSessions > 0 {
		p.Signals.SSHSessions--
	}
	writeJSON(w, http.StatusOK, map[string]int{"ssh_sessions": p.Signals.SSHSessions})
	return nil
}

// internalHosts answers an ask with `wait` in the versioned shape at once:
// like the webhook table's, this fake holds none.
func (f *Fake) internalHosts(w http.ResponseWriter, r *http.Request) *apiError {
	hosts := f.hosts
	if hosts == nil {
		hosts = []Host{{
			HostID: hostID, WGPubkey: "fakewgpubkey0000000000000000000000000000000=", WGIP: "10.64.0.1",
			GuestCIDR: "10.64.4.0/22", State: "ready",
		}}
	}
	if r.URL.Query().Get("wait") == "" {
		writeJSON(w, http.StatusOK, hosts)
		return nil
	}
	b, _ := json.Marshal(hosts) // plain strings
	writeJSON(w, http.StatusOK, map[string]any{"version": fmt.Sprintf("%x", sha256.Sum256(b))[:16], "hosts": hosts})
	return nil
}

func (f *Fake) internalGatewayCerts(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		PublicKey string `json:"public_key"`
		ProjectID string `json:"project_id"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if !strings.HasPrefix(body.PublicKey, "ssh-") {
		return invalid("public_key: must be an OpenSSH public key")
	}
	p, ok := f.projects[body.ProjectID]
	if !ok || p.destroyed {
		return notFound("project")
	}
	f.serial++
	line := fmt.Sprintf("ssh-ed25519-cert-v01@openssh.com AAAA...fake serial %d principal %s key_id %s:via-gateway", f.serial, p.ID, p.ID)
	expires := f.now().Add(sshca.GatewayCertTTL)
	if f.opts.CA != nil {
		pub, err := sshca.ParsePublicKey(body.PublicKey)
		if err != nil {
			return invalid("public_key: %v", err)
		}
		u := f.users[p.owner]
		signed, err := f.opts.CA.User.SignUser(sshca.UserCert{PublicKey: pub, KeyID: u.ID + ":" + u.Handle + ":via-gateway", Principals: []string{p.ID},
			Serial: f.serial, ValidAfter: f.now().Add(-time.Minute), ValidBefore: expires})
		if err != nil {
			return errf("internal", "signing: %v", err)
		}
		line = sshca.Marshal(signed)
	}
	f.gatewayCerts++
	writeJSON(w, http.StatusOK, map[string]any{"certificate": line, "expires_at": expires})
	return nil
}

func (f *Fake) internalEvents(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		SourceIP string `json:"source_ip"`
		Agent    string `json:"agent"`
		Kind     string `json:"kind"`
		Summary  string `json:"summary"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.SourceIP == "" || body.Kind == "" {
		return invalid("source_ip and kind are required")
	}
	for _, p := range f.projects {
		if p.destroyed || p.GuestIP == "" || p.GuestIP != body.SourceIP {
			continue
		}
		key := body.Agent + "\x00" + body.Kind + "\x00" + f.now().Format(time.RFC3339)
		if p.eventKeys[key] {
			writeJSON(w, http.StatusOK, map[string]any{"deduped": true})
			return nil
		}
		p.eventKeys[key] = true
		ev := f.event(p, body.Kind, body.Agent, body.Summary)
		writeJSON(w, http.StatusOK, map[string]any{"id": ev.ID, "deduped": false})
		return nil
	}
	return notFound("project for source_ip")
}

// nilIfEmpty is a JSON null for "", the shape the real api gives a
// nullable id.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CheckoutRemote is the checkout remote project id was created with, ""
// for none (I-1918).
func (f *Fake) CheckoutRemote(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[id]; p != nil {
		return p.checkoutRemote
	}
	return ""
}

// notRestored is what a restore as a new project leaves with src, as the
// api answers it (ENG-411): its secrets' and triggers' names.
func notRestored(src *project) map[string]any {
	secrets, triggers := []string{}, []string{}
	for name := range src.secrets {
		secrets = append(secrets, name)
	}
	for _, t := range src.triggers {
		triggers = append(triggers, t.Name)
	}
	sort.Strings(secrets)
	sort.Strings(triggers)
	return map[string]any{"secrets": secrets, "triggers": triggers}
}
