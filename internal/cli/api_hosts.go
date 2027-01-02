package cli

import (
	"context"
	"net/url"
	"time"
)

// Hosts the user owns (DECISIONS I-1366, I-1370): `GET /hosts`,
// `POST /hosts` and `DELETE /hosts/{id}`. A host belongs to one account,
// runs only that account's machines, and joins with a single-use token
// the api mints per `POST /hosts`.

// Host is a row of GET /hosts.
type Host struct {
	// Locked is set while the host is a Mac logged in with its screen
	// locked: resting machines keep their memory until the unlock
	// (DECISIONS I-1726). Absent from older apis and other hosts.
	Locked bool `json:"locked,omitempty"`
	// MemoryShort is set while the host is a Mac that swaps for want of
	// memory (DECISIONS I-2698).
	MemoryShort *HostMemoryShort `json:"memory_short,omitempty"`
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	State       string           `json:"state"`
	// Provider is where it runs (`mac`, `metal`): what `repose host add`
	// said, then what the host says it runs once it registers (I-1746).
	// Arch is its machine architecture (`aarch64`, `x86_64`), empty until
	// it registers.
	Provider   string   `json:"provider,omitempty"`
	Arch       string   `json:"arch,omitempty"`
	LocalAddrs []string `json:"local_addrs,omitempty"`
	// MemBytes, VCPUs and Cores are the hardware as of the host's last
	// hostd start (I-1746); 0 before it registers.
	MemBytes int64 `json:"mem_bytes"`
	// FreeMemBytes is what an online host that shares its memory has
	// free, the figure placement uses (I-1630, I-1654); absent on others
	// and from an older api.
	FreeMemBytes *int64 `json:"free_mem_bytes,omitempty"`
	VCPUs        int    `json:"vcpus"`
	Cores        int    `json:"cores"`
	// DiskBytes and DiskFreeBytes are the disk pool its machines share and
	// what of it is free, as its last heartbeat said (DECISIONS I-1992);
	// absent before it reports a size and from an older api.
	DiskBytes     *int64 `json:"disk_bytes,omitempty"`
	DiskFreeBytes *int64 `json:"disk_free_bytes,omitempty"`
	// SnapshotAtRisk is a host whose pool is past the mark where LVM
	// refuses a new thin volume: a destroy there may keep no final
	// snapshot (I-1994).
	SnapshotAtRisk bool `json:"snapshot_at_risk,omitempty"`
	// Projects is how many of the account's live machines are placed on
	// it; RunningProjects how many of those hold memory right now.
	Projects        int `json:"projects"`
	RunningProjects int `json:"running_projects"`
	// Snapshots counts the snapshots kept on its disk, which removing it
	// deletes (DECISIONS I-1542); 0 from an api older than that.
	Snapshots int `json:"snapshots,omitempty"`
	// HasRemoteStorage is true when the account configured BYO S3 off-host
	// snapshot storage (DECISIONS I-3048).
	HasRemoteStorage bool `json:"has_remote_storage,omitempty"`
	// HostdVersion, LastUpdate and UpdateHoldUntil are the host's hostd,
	// its last update and the owner's hold (DECISIONS I-2065, I-2066).
	HostdVersion    string      `json:"hostd_version,omitempty"`
	LastUpdate      *HostUpdate `json:"last_update,omitempty"`
	UpdateHoldUntil *time.Time  `json:"update_hold_until,omitempty"`
	// Freeze is whether a Linux host saves machines' memory (DECISIONS
	// I-2722); nil from a Mac and from an older host or api.
	Freeze *HostFreeze `json:"freeze,omitempty"`
	// Voice is whether an Apple Silicon Mac host serves Workspace voice
	// dictation via pinned headless Hex (DECISIONS I-2819); nil elsewhere.
	Voice *HostVoice `json:"voice,omitempty"`
	LastHeartbeatAt *time.Time  `json:"last_heartbeat_at"`
	RegisteredAt    *time.Time  `json:"registered_at"`
	CreatedAt       time.Time   `json:"created_at"`
	// JoinToken and Install are set on the create answer alone: the
	// token is single-use and is never shown again.
	JoinToken          string     `json:"join_token,omitempty"`
	JoinTokenExpiresAt *time.Time `json:"join_token_expires_at,omitempty"`
	Install            *Install   `json:"install,omitempty"`
}

// HostMemoryShort names the machine that holds the most of a short host's
// memory, or, when its other programs hold more, what they do; empty when
// nobody knows.
type HostMemoryShort struct {
	OtherProgramsBytes int64  `json:"other_programs_bytes,omitempty"`
	MostHeldBy         string `json:"most_held_by,omitempty"`
	MostHeldBytes      int64  `json:"most_held_bytes,omitempty"`
}

// HostFreeze is OwnedHost.freeze: on, or why the host saves no machine's
// memory (off, no_tpm, no_tools, no_key), the owner's choice, and whether its
// wrapping key is sealed to a TPM 2.0.
type HostFreeze struct {
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	TPM    bool   `json:"tpm"`
}

// HostVoice is OwnedHost.voice: opt-in host GPU speech-to-text state
// (off, installing, on, no_room, error), the owner's choice, model, and ready flag.
type HostVoice struct {
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	Model  string `json:"model,omitempty"`
	Ready  bool   `json:"ready"`
}

// Install is the step the user runs on the machine itself. The api
// composes it, token included, so the install path can change without a
// CLI release. Command is empty while no install line is recorded for
// the host's kind, and then the token and URL are all there is to give.
type Install struct {
	Command string `json:"command"`
	// Argument is what the step takes, on its own: the join bundle, the
	// token with the machine's place on the hub inside it (DECISIONS
	// I-1380). It is what stdout carries when no line is recorded, so a
	// user with the docs page can still run the step by hand.
	Argument string `json:"argument,omitempty"`
	URL      string `json:"url"`
	// JoinFile is the CLI's, never the api's: where `repose host add
	// --json` put the argument instead of printing it (DECISIONS I-1614).
	JoinFile string `json:"join_file,omitempty"`
}

// CreateHostRequest is POST /hosts. An empty Name lets the api name it.
type CreateHostRequest struct {
	Name string `json:"name,omitempty"`
	// Provider is `mac` when the host is this Mac, which `repose host
	// add` installs on (DECISIONS I-1700): a create waiting for it says
	// "your Mac". Empty is the api's `metal`.
	Provider string `json:"provider,omitempty"`
}

func (c *Client) ListHosts(ctx context.Context) ([]Host, error) {
	out := []Host{}
	if err := c.get(ctx, "/hosts", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) CreateHost(ctx context.Context, req CreateHostRequest) (*Host, error) {
	var out Host
	if err := c.post(ctx, "/hosts", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteHost(ctx context.Context, id string) error {
	return c.DeleteHostForce(ctx, id, false)
}

func (c *Client) DeleteHostForce(ctx context.Context, id string, force bool) error {
	path := "/hosts/" + url.PathEscape(id)
	if force {
		path += "?force=true"
	}
	return c.delete(ctx, path, nil)
}

// HostStorage is GET/PUT/DELETE /hosts/storage (DECISIONS I-3048).
type HostStorage struct {
	Configured    bool       `json:"configured"`
	Bucket        string     `json:"bucket,omitempty"`
	Region        string     `json:"region,omitempty"`
	Endpoint      string     `json:"endpoint,omitempty"`
	Prefix        string     `json:"prefix,omitempty"`
	DisableSSE    bool       `json:"disable_sse,omitempty"`
	AccessKeyHint string     `json:"access_key_hint,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// PutHostStorageRequest is PUT /hosts/storage (DECISIONS I-3048).
type PutHostStorageRequest struct {
	Bucket          string `json:"bucket"`
	Region          string `json:"region"`
	Endpoint        string `json:"endpoint,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	DisableSSE      bool   `json:"disable_sse,omitempty"`
}

// TestHostStorageResult is POST /hosts/storage/test (DECISIONS I-3048).
type TestHostStorageResult struct {
	OK bool `json:"ok"`
}

func (c *Client) GetHostStorage(ctx context.Context) (*HostStorage, error) {
	var out HostStorage
	if err := c.get(ctx, "/hosts/storage", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PutHostStorage(ctx context.Context, req PutHostStorageRequest) (*HostStorage, error) {
	var out HostStorage
	if err := c.put(ctx, "/hosts/storage", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TestHostStorage(ctx context.Context) (*TestHostStorageResult, error) {
	var out TestHostStorageResult
	if err := c.post(ctx, "/hosts/storage/test", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteHostStorage(ctx context.Context) (*HostStorage, error) {
	var out HostStorage
	if err := c.delete(ctx, "/hosts/storage", &out); err != nil {
		return nil, err
	}
	return &out, nil
}
