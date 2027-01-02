// Package desktopd implements the local background sidecar daemon
// (cmd/repose-desktopd) for the Repose Native Desktop App.
//
// Wire contracts are specified in docs/interfaces/desktop-daemon.md.
package desktopd

import (
	"time"

	"github.com/google/uuid"
)

// newID generates a UUIDv7 string matching docs/interfaces/README.md.
func newID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

// ---------- Error Envelope ----------

type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Detail  map[string]any `json:"detail,omitempty"`
}

// ---------- Discovery Line (--print-endpoint) ----------

type EndpointInfo struct {
	Addr    string `json:"addr"`
	Socket  string `json:"socket"`
	Token   string `json:"token"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Mode    string `json:"mode"`
}

// ---------- Health & Auth ----------

type DesktopLimits struct {
	Projects int `json:"projects"`
	XL       int `json:"xl"`
	MemoryGB int `json:"memory_gb"`
	DiskGB   int `json:"disk_gb"`
	EgressGB int `json:"egress_gb"`
	Hosts    int `json:"hosts"`
}

type DesktopUser struct {
	ID            string        `json:"id"`
	Handle        string        `json:"handle"`
	Email         string        `json:"email"`
	GitHubLogin   string        `json:"github_login"`
	Plan          string        `json:"plan"`
	BillingStatus string        `json:"billing_status"`
	Limits        DesktopLimits `json:"limits"`
}

type HealthResponse struct {
	OK             bool         `json:"ok"`
	Version        string       `json:"version"`
	Mode           string       `json:"mode"`
	Authenticated  bool         `json:"authenticated"`
	AuthSource     string       `json:"auth_source"`
	APIURL         string       `json:"api_url"`
	User           *DesktopUser `json:"user"`
	ActiveMachines int          `json:"active_machines"`
	TotalMachines  int          `json:"total_machines"`
	ActiveTunnels  int          `json:"active_tunnels"`
	PendingAsks    int          `json:"pending_asks"`
	ActiveBridges  int          `json:"active_bridges"`
}

type LoginRequest struct {
	Method      string `json:"method"`       // "pkce" (default) | "device_code"
	OpenBrowser *bool  `json:"open_browser"` // default true
}

type LoginResponse struct {
	Status                  string       `json:"status"` // "authenticated" | "pending"
	AuthURL                 string       `json:"auth_url,omitempty"`
	User                    *DesktopUser `json:"user,omitempty"`
	UserCode                string       `json:"user_code,omitempty"`
	VerificationURI         string       `json:"verification_uri,omitempty"`
	VerificationURIComplete string       `json:"verification_uri_complete,omitempty"`
	ExpiresIn               int          `json:"expires_in,omitempty"`
}

// ---------- SSE Events ----------

type SSEEnvelope struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Machine   string `json:"machine,omitempty"`
	Payload   any    `json:"payload"`
}

type DesktopNotification struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // ask_waiting | turn_done | turn_error | tunnel_remapped | bridge_blocked | machine_state
	Title     string `json:"title"`
	Body      string `json:"body"`
	Machine   string `json:"machine"`
	AskID     string `json:"ask_id"`
	ThreadID  string `json:"thread_id"`
	Urgency   string `json:"urgency"`
	CreatedAt string `json:"created_at"`
}

// ---------- Fleet & Machine Lifecycle ----------

type MachineResting struct {
	Since string `json:"since"`
	Tier  string `json:"tier"` // "paused" | "frozen"
}

type DesktopMachine struct {
	ID                 string          `json:"id"`
	Slug               string          `json:"slug"`
	Name               string          `json:"name"`
	State              string          `json:"state"`
	Resting            *MachineResting `json:"resting"`
	Size               string          `json:"size"`
	HostName           string          `json:"host_name"`
	Placement          string          `json:"placement"`
	IsLocal            bool            `json:"is_local"`
	MemoryMB           int             `json:"memory_mb"`
	MemoryUsedMB       int             `json:"memory_used_mb"`
	DiskGB             int             `json:"disk_gb"`
	DiskUsedGB         float64         `json:"disk_used_gb"`
	KeepAwake          bool            `json:"keep_awake"`
	NotifyWhenAway     bool            `json:"notify_when_away"`
	DefaultRepo        string          `json:"default_repo"`
	GuestRuntime       string          `json:"guest_runtime"`
	BaseVersion        string          `json:"base_version"`
	PendingBaseVersion *string         `json:"pending_base_version"`
	HostUnreachable    bool            `json:"host_unreachable"`
	LastError          *string         `json:"last_error"`
	ActivePorts        int             `json:"active_ports"`
	ActiveTunnels      int             `json:"active_tunnels"`
	AutoForwardEnabled bool            `json:"auto_forward_enabled"`
	BridgeActive       bool            `json:"bridge_active"`
	BrowserActive      bool            `json:"browser_active"`
	PendingApprovals   int             `json:"pending_approvals"`
	PendingAsks        int             `json:"pending_asks"`
	ActiveThreads      int             `json:"active_threads"`
	WorkspaceTransport string          `json:"workspace_transport,omitempty"`
	BrowserTransport   string          `json:"browser_transport,omitempty"`
	SSHConnected       bool            `json:"ssh_connected,omitempty"`
	CreatedAt          string          `json:"created_at"`
	StartedAt          *string         `json:"started_at"`
}

type FleetResponse struct {
	Machines      []DesktopMachine `json:"machines"`
	NeedsYouCount int              `json:"needs_you_count"`
	ActiveCount   int              `json:"active_count"`
	PendingAsks   int              `json:"pending_asks"`
}

type CreateMachineRequest struct {
	Name      string `json:"name"`
	Size      string `json:"size"`
	Repo      string `json:"repo"`
	Clone     bool   `json:"clone"`
	Placement string `json:"placement"`
	Host      string `json:"host"`
}

type MachineActionRequest struct {
	Wait     *bool `json:"wait,omitempty"`
	Snapshot *bool `json:"snapshot,omitempty"`
	// Size is what the "size" action changes the machine to.
	Size string `json:"size,omitempty"`
}

type MachineActionResponse struct {
	Machine DesktopMachine `json:"machine"`
	OpID    string         `json:"op_id"`
}

// ---------- Port Tunnels ----------

type MachineTunnelState struct {
	AutoForwardEnabled bool `json:"auto_forward_enabled"`
	SSHConnected       bool `json:"ssh_connected"`
	MasterPID          int  `json:"master_pid"`
}

type ForwardTunnel struct {
	ID         string `json:"id"`
	Machine    string `json:"machine"`
	Direction  string `json:"direction"` // "guest_to_laptop"
	GuestPort  int    `json:"guest_port"`
	GuestHost  string `json:"guest_host"`
	LaptopPort int    `json:"laptop_port"`
	Remapped   bool   `json:"remapped"`
	Process    string `json:"process"`
	URL        string `json:"url"`
	Status     string `json:"status"` // "active" | "retrying" | "failed"
	Error      string `json:"error"`
}

type ReverseTunnel struct {
	ID          string `json:"id"`
	Machine     string `json:"machine"`
	Direction   string `json:"direction"` // "laptop_to_guest"
	MachinePort int    `json:"machine_port"`
	LaptopPort  int    `json:"laptop_port"`
	Process     string `json:"process"`
	Status      string `json:"status"` // "active" | "retrying" | "failed"
	Error       string `json:"error"`
}

type TunnelsResponse struct {
	Machines map[string]MachineTunnelState `json:"machines"`
	Forwards []ForwardTunnel               `json:"forwards"`
	Reverses []ReverseTunnel               `json:"reverses"`
}

type AutoForwardRequest struct {
	Enabled bool `json:"enabled"`
}

type AutoForwardResponse struct {
	Machine            string          `json:"machine"`
	AutoForwardEnabled bool            `json:"auto_forward_enabled"`
	Forwards           []ForwardTunnel `json:"forwards"`
}

type AddReverseRequest struct {
	LaptopPort  int `json:"laptop_port"`
	MachinePort int `json:"machine_port"`
}

type AddReverseResponse struct {
	Reverse ReverseTunnel `json:"reverse"`
}

type DeleteReverseResponse struct {
	OK          bool   `json:"ok"`
	Machine     string `json:"machine"`
	MachinePort int    `json:"machine_port"`
}

// ---------- Laptop Chrome Bridge ----------

type BridgeNavEntry struct {
	Timestamp string `json:"timestamp"`
	Place     string `json:"place"`
	Blocked   bool   `json:"blocked"`
}

type BridgeStatus struct {
	Machine       string           `json:"machine"`
	Active        bool             `json:"active"`
	State         string           `json:"state"` // inactive | starting | waiting_chrome_approval | active | error
	Browser       string           `json:"browser"`
	SwitchMode    bool             `json:"switch_mode"`
	Allow         []string         `json:"allow"`
	AgentAttached bool             `json:"agent_attached"`
	StartedAt     *string          `json:"started_at"`
	Error         string           `json:"error"`
	RecentNavs    []BridgeNavEntry `json:"recent_navs"`
}

type BridgeStartRequest struct {
	Allow       []string `json:"allow"`
	CDP         string   `json:"cdp"`
	UserDataDir string   `json:"user_data_dir"`
	OpenInspect *bool    `json:"open_inspect"`
	UpdateAllow bool     `json:"update_allow,omitempty"`
}

type BridgeEvent struct {
	Status BridgeStatus    `json:"status"`
	Nav    *BridgeNavEntry `json:"nav,omitempty"`
}

// ---------- Machine Browser / Desktop Viewer ----------

type BrowserStatus struct {
	Machine       string `json:"machine"`
	Active        bool   `json:"active"`
	Transport     string `json:"transport"` // ssh_vnc | gateway_ticket | local_ws | demo_rfb
	RFBWSPath     string `json:"rfb_ws_path"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	IdleTimeoutS  int    `json:"idle_timeout_s"`
	ActiveViewers int    `json:"active_viewers"`
}

// ---------- Open Editor ----------

type OpenEditorRequest struct {
	Editor   string `json:"editor"`
	Checkout string `json:"checkout"`
}

type OpenEditorResponse struct {
	OK       bool   `json:"ok"`
	Machine  string `json:"machine"`
	Editor   string `json:"editor"`
	Label    string `json:"label"`
	Host     string `json:"host"`
	Dir      string `json:"dir"`
	Launched bool   `json:"launched"`
	Link     string `json:"link"`
}

// ---------- Pending Asks ----------

type AskLink struct {
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

type AskGrant struct {
	ConnectorID      string  `json:"connector_id"`
	Connector        string  `json:"connector"`
	Kind             string  `json:"kind"`
	Scope            string  `json:"scope"`
	ScopeDescription string  `json:"scope_description"`
	DurationS        int     `json:"duration_s"`
	Repeat           bool    `json:"repeat"`
	Confirm          bool    `json:"confirm"`
	RecentGrants     int     `json:"recent_grants"`
	LiveScope        string  `json:"live_scope"`
	LiveUntil        *string `json:"live_until"`
}

type DesktopAsk struct {
	ID          string    `json:"id"`
	Machine     string    `json:"machine"`
	ProjectID   string    `json:"project_id"`
	ThreadID    string    `json:"thread_id"`
	Kind        string    `json:"kind"` // question | connector_grant | secret | tool_exec
	Agent       string    `json:"agent"`
	Window      string    `json:"window"`
	Text        string    `json:"text"`
	Options     []string  `json:"options"`
	State       string    `json:"state"` // pending | answered | cancelled | expired
	Secret      string    `json:"secret"`
	Link        *AskLink  `json:"link"`
	Grant       *AskGrant `json:"grant"`
	ToolName    string    `json:"tool_name"`
	ToolPattern string    `json:"tool_pattern"`
	Command     string    `json:"command"`
	CreatedAt   string    `json:"created_at"`
	ExpiresAt   string    `json:"expires_at"`
}

type AsksResponse struct {
	Asks []DesktopAsk `json:"asks"`
}

type AskReplyRequest struct {
	Decision       string `json:"decision"`
	Answer         string `json:"answer"`
	SecretValueB64 string `json:"secret_value_b64"`
	ApprovalScope  string `json:"approval_scope"`
	DurationS      int    `json:"duration_s"`
	Scope          string `json:"scope"`
}

type AskReplyResponse struct {
	Ask DesktopAsk `json:"ask"`
	OK  bool       `json:"ok"`
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}
