// Package state is hostd's bbolt store: the guest table Hello is built from,
// the IP index allocation, the command idempotency records, and host flags.
// The guest Manager is the single writer; readers are the stream and the
// operator subcommands.
package state

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// SchemaVersion is bumped when a bucket layout changes. A downgraded hostd
// that finds a newer version refuses to start rather than misread it.
const SchemaVersion = 1

var (
	bucketMeta     = []byte("meta")
	bucketGuests   = []byte("guests")
	bucketIPs      = []byte("ips")
	bucketCommands = []byte("commands")
	// bucketImages holds one record per erofs base bundle in the host's
	// image cache (DECISIONS I-1478): additive, so no schema bump, and a
	// hostd older than it never opens the bucket.
	bucketImages = []byte("base_images")
	keySchema    = []byte("schema_version")
	keyDraining  = []byte("draining")
	// keyHostBootID is the host boot id the last Reconcile ran under
	// (DECISIONS I-645): a different one at the next start means the host
	// restarted, and guests found running with no hypervisor are marked.
	keyHostBootID = []byte("host_boot_id")
	// keyHostdStoppedAt is when hostd last stopped gracefully, read and
	// cleared by the next Reconcile: a guest its monitor saw exit just
	// before is one a host shutdown stopped (DECISIONS I-645).
	keyHostdStoppedAt = []byte("hostd_stopped_at")
	// keyWorkspaceBinary holds the last verified SetWorkspaceBinary payload
	// (DECISIONS I-2096) so hostd restarts reconcile booting/waking guests
	// immediately before api OnHello arrives. Additive in bucketMeta.
	keyWorkspaceBinary = []byte("workspace_binary")
	// bucketLayer holds the last SetLayer, what hostd knows of each
	// guest's layer, and the versions that failed (DECISIONS I-2688).
	// Additive: an older hostd never opens it.
	bucketLayer = []byte("guest_layer")
)

// ErrNotFound is returned for a missing guest or command.
var ErrNotFound = errors.New("not found")

// ErrLocked is returned when another hostd holds the database.
var ErrLocked = errors.New("hostd already running")

// Guest is one row of the guest table. Secrets are never stored here.
type Guest struct {
	GuestID     string `json:"guest_id"`
	ProjectID   string `json:"project_id"`
	UserID      string `json:"user_id,omitempty"`
	ProjectSlug string `json:"project_slug,omitempty"`
	RemoteURL   string `json:"remote_url,omitempty"`
	Class       string `json:"class"`
	VolumeBytes uint64 `json:"volume_bytes"`
	// MemMiB is the memory this guest's VM was started with, when the
	// host sizes each start to what is left of its memory (a Mac,
	// Config.CommitMemMiB, DECISIONS I-1666); 0 is the class's.
	MemMiB uint64 `json:"mem_mib,omitempty"`
	// VCPUs is the vCPUs this guest's VM was started with, when the host
	// sizes each start to what is left of its cores (Config.CommitVCPUs);
	// 0 is the class's.
	VCPUs         uint32 `json:"vcpus,omitempty"`
	SystemClosure string `json:"system_closure"`
	// BaseVersion is the erofs base an erofs guest boots (DECISIONS
	// I-1458, I-1478): the base_versions label of the bundle under the
	// host's image cache. Empty on a Nix guest, whose system is
	// SystemClosure; exactly one of the two is set on a guest that was
	// ever created or restored here.
	BaseVersion string `json:"base_version,omitempty"`
	// BaseNeedsFetch is set when reconcile found BaseVersion's bundle
	// missing from the cache (a disk wipe, or a GC that raced a record):
	// the guest is reported as it is, and its next start fetches the
	// bundle again from that start's base_image (I-1484).
	BaseNeedsFetch bool `json:"base_needs_fetch,omitempty"`
	// GPU enables opt-in Apple Silicon GPU passthrough on owned macOS 27+
	// Mac hosts (DECISIONS I-2808).
	GPU bool `json:"gpu,omitempty"`
	// DiskFault is set when the host's thin pool ran out of space while
	// this guest ran (DECISIONS I-1992): its writes failed, and ext4
	// inside has likely gone read-only with errors recorded. The next
	// start runs e2fsck -fp on the volume before the boot and clears it.
	DiskFault bool `json:"disk_fault,omitempty"`
	// Menu is the last MenuSpec a create, start or ApplyConfig carried
	// for an erofs guest, as protobuf bytes, so a boot whose StartGuest
	// brings none still replays the project's menu after a base bump
	// (I-1482). Package names are tenant content: stored, never logged.
	Menu []byte `json:"menu,omitempty"`
	// PastClosures are the system closures this guest ran before, newest
	// first, at most MaxPastClosures: its store view holds them too, since
	// its nix database still lists their paths as valid (I-463).
	PastClosures []string `json:"past_closures,omitempty"`
	// LastGoodClosure is the newest system closure this guest's disk is
	// known to run: one that reached Ready at a boot, or that guestd
	// switched to in place. A boot of another closure that never reaches
	// Ready boots this one instead, once (DECISIONS I-590). Empty on a
	// record from before then until the guest next boots or switches, and
	// on a new or restored guest until its first boot.
	LastGoodClosure string `json:"last_good_closure,omitempty"`
	// BootFallback is the last boot that fell back to LastGoodClosure,
	// kept so a command resent with the same id answers the same way.
	BootFallback *BootFallback `json:"boot_fallback,omitempty"`
	// Interrupted is set when a host restart took the guest down while it
	// ran: hostd's first start in the new boot found it running or
	// starting with no hypervisor (DECISIONS I-645). It is cleared when
	// the guest next reaches running, and by a stop, a destroy or a
	// restore. Hello carries it, so the api restarts the guest once.
	Interrupted *Interrupted `json:"interrupted,omitempty"`
	// Crashed is set while hostd brings back a machine whose hypervisor
	// kept ending, with the next try's time (guest/crash.go, DECISIONS
	// I-2683). A stop, a start or an hour of running clears it.
	Crashed *Crashed `json:"crashed,omitempty"`
	// Resting is set while the guest's vCPUs are stopped and its memory
	// stays resident on the host (DECISIONS I-818): an idle pause. It is
	// a marker on a guest whose State stays `running`, never a state of
	// its own, and only a pause and a wake write it. Hello carries it as
	// GuestStatus.resting_at, so the api knows a guest came back resting
	// after a hostd restart.
	Resting *Resting `json:"resting,omitempty"`
	// BurstDenied is set while the api has withdrawn this guest's burst:
	// its account used the period's burst core-hours and overage is off,
	// so the guest runs on the base cores its class sells until the
	// period ends (DECISIONS I-1128). It is stored rather than held in
	// memory so a hostd restart does not hand the cores back, and it
	// rides in Hello as GuestStatus.burst_denied for the api's reconcile.
	// The default is false, which is "may burst": a host that has heard
	// nothing from the api bursts.
	BurstDenied bool              `json:"burst_denied,omitempty"`
	State       string            `json:"state"`
	Reason      string            `json:"reason,omitempty"`
	IP          string            `json:"ip"`
	MAC         string            `json:"mac"`
	Tap         string            `json:"tap"`
	CID         uint32            `json:"vsock_cid"`
	IPIndex     uint32            `json:"ip_index"`
	Env         map[string]string `json:"env,omitempty"`
	Principals  []string          `json:"principals,omitempty"`
	SSHCAPub    string            `json:"ssh_ca_pub,omitempty"`
	HooksConfig []byte            `json:"hooks_config,omitempty"`
	ProjectJSON []byte            `json:"project_json,omitempty"`
	Kernel      string            `json:"kernel,omitempty"`
	Initrd      string            `json:"initrd,omitempty"`
	BootID      string            `json:"boot_id,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

// BootFallback records a boot of Failed that never reached Ready and was
// replaced by a boot of the guest's last good closure. Code and Message
// are hostd's fixed classification of the failure (never console text).
type BootFallback struct {
	CommandID string    `json:"command_id"`
	Failed    string    `json:"failed"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	At        time.Time `json:"at"`
}

// Interrupted records a guest a host restart took down (DECISIONS I-645).
// BootID is the boot whose first reconcile found it; PrevState is the
// state it had then (running or starting).
type Interrupted struct {
	BootID    string    `json:"boot_id"`
	At        time.Time `json:"at"`
	PrevState string    `json:"prev_state"`
}

// Crashed records a machine that used up its quick restarts at Since and
// is booted again at Next (DECISIONS I-2683).
type Crashed struct {
	Since time.Time `json:"since"`
	Next  time.Time `json:"next"`
}

// Resting records an idle pause (DECISIONS I-818). Since is when the
// hypervisor was paused; Reason is the lower_snake word the pause was
// asked for with (`idle`, `operator`); NextTimer is the next user timer
// elapse hostd read inside the guest before it paused, zero when the
// guest has none, and is what the armed timer wake fires on.
type Resting struct {
	Since     time.Time `json:"since"`
	Reason    string    `json:"reason,omitempty"`
	NextTimer time.Time `json:"next_timer,omitempty"`
	// StayPaused keeps this rest paused: it is never frozen (a machine
	// with a webhook URL, DECISIONS I-1818).
	StayPaused bool `json:"stay_paused,omitempty"`
	// FreezeAfterS optionally overrides the host's --freeze-after with a
	// shorter per-rest freeze line in seconds (DECISIONS I-2362).
	FreezeAfterS uint32 `json:"freeze_after_s,omitempty"`
}

// BaseImage is one erofs base bundle in the host's image cache
// (DECISIONS I-1478): the directory <images-dir>/<version>-<arch>/ holds
// its kernel, initramfs and rootfs.erofs. FetchedAt is when the fetch
// finished, which is what "the newest fetched" is measured by;
// UnreferencedSince is when GC first found no guest naming it, zero
// while one does.
type BaseImage struct {
	Key               string    `json:"key"` // <version>-<arch>
	Version           string    `json:"version"`
	Arch              string    `json:"arch"`
	Bytes             uint64    `json:"bytes"`
	FetchedAt         time.Time `json:"fetched_at"`
	UnreferencedSince time.Time `json:"unreferenced_since,omitempty"`
	// Digests are the SHA-256 of the kernel, initramfs and rootfs the
	// bundle was checked against, separated by spaces (DECISIONS I-2675);
	// empty on a record from before that.
	Digests string `json:"digests,omitempty"`
}

// WorkspaceBinary is the persisted target for zero-restart repose-workspace
// binary hot-swaps (DECISIONS I-2096).
type WorkspaceBinary struct {
	ManifestJSON   []byte    `json:"manifest_json"`
	Security       bool      `json:"security,omitempty"`
	AllowDowngrade bool      `json:"allow_downgrade,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MaxPastClosures bounds Guest.PastClosures.
const MaxPastClosures = 16

// Command is an idempotency record. Status is "started" until the result is
// stored, then "done".
type Command struct {
	CommandID string    `json:"command_id"`
	Kind      string    `json:"kind"`
	GuestID   string    `json:"guest_id,omitempty"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	DoneAt    time.Time `json:"done_at,omitempty"`
	Result    []byte    `json:"result,omitempty"`
}

// DB is the open store.
type DB struct {
	db   *bolt.DB
	path string
}

// Open opens or creates the store. A second opener gets ErrLocked within a
// second; a newer schema is refused.
func Open(path string) (*DB, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		if errors.Is(err, bolterrors.ErrTimeout) {
			return nil, fmt.Errorf("%w: %s is locked", ErrLocked, path)
		}
		return nil, fmt.Errorf("open state %s: %w", path, err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketMeta, bucketGuests, bucketIPs, bucketCommands, bucketImages} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		m := tx.Bucket(bucketMeta)
		if v := m.Get(keySchema); v != nil {
			var have int
			if err := json.Unmarshal(v, &have); err != nil {
				return fmt.Errorf("schema version unreadable: %w", err)
			}
			if have > SchemaVersion {
				return fmt.Errorf("state schema %d is newer than this hostd's %d; refusing to start", have, SchemaVersion)
			}
			return nil
		}
		v, _ := json.Marshal(SchemaVersion)
		return m.Put(keySchema, v)
	})
	if err != nil {
		_ = db.Close() // returning the schema error; a close failure adds nothing
		return nil, fmt.Errorf("state %s: %w", path, err)
	}
	return &DB{db: db, path: path}, nil
}

// Path is the file the store lives in.
func (d *DB) Path() string { return d.path }

// Close closes the store.
func (d *DB) Close() error { return d.db.Close() }

// PutGuest writes a guest row.
func (d *DB) PutGuest(g *Guest) error {
	g.UpdatedAt = time.Now().UTC()
	if g.CreatedAt.IsZero() {
		g.CreatedAt = g.UpdatedAt
	}
	v, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketGuests).Put([]byte(g.GuestID), v)
	})
}

// GetGuest reads one guest row.
func (d *DB) GetGuest(id string) (*Guest, error) {
	var g *Guest
	err := d.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketGuests).Get([]byte(id))
		if v == nil {
			return ErrNotFound
		}
		g = &Guest{}
		return json.Unmarshal(v, g)
	})
	return g, err
}

// DeleteGuest removes a guest row.
func (d *DB) DeleteGuest(id string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketGuests).Delete([]byte(id))
	})
}

// ListGuests returns every guest row in id order.
func (d *DB) ListGuests() ([]*Guest, error) {
	var out []*Guest
	err := d.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketGuests).ForEach(func(_, v []byte) error {
			g := &Guest{}
			if err := json.Unmarshal(v, g); err != nil {
				return err
			}
			out = append(out, g)
			return nil
		})
	})
	return out, err
}

// SetGuestState updates state and reason atomically and returns the row.
func (d *DB) SetGuestState(id, st, reason string) (*Guest, error) {
	var g *Guest
	err := d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketGuests)
		v := b.Get([]byte(id))
		if v == nil {
			return ErrNotFound
		}
		g = &Guest{}
		if err := json.Unmarshal(v, g); err != nil {
			return err
		}
		g.State, g.Reason, g.UpdatedAt = st, reason, time.Now().UTC()
		nv, err := json.Marshal(g)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), nv)
	})
	return g, err
}

// SetBurstAllowed records the api's burst permission for a guest
// (DECISIONS I-1128). It is a state the api sets, so the same value twice
// changes nothing and a resend is harmless. A guest that is gone is not
// an error: the api may answer for an account whose machine was destroyed
// between the allowance check and the command.
func (d *DB) SetBurstAllowed(id string, allowed bool) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketGuests)
		v := b.Get([]byte(id))
		if v == nil {
			return nil
		}
		g := &Guest{}
		if err := json.Unmarshal(v, g); err != nil {
			return err
		}
		if g.BurstDenied == !allowed {
			return nil
		}
		g.BurstDenied, g.UpdatedAt = !allowed, time.Now().UTC()
		nv, err := json.Marshal(g)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), nv)
	})
}

func idxKey(i uint32) []byte {
	var k [4]byte
	binary.BigEndian.PutUint32(k[:], i)
	return k[:]
}

// AllocIndex reserves the lowest free index in [0, max] for guestID, or
// returns the one it already holds.
func (d *DB) AllocIndex(guestID string, max uint32) (uint32, error) {
	var got uint32
	err := d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketIPs)
		var found bool
		err := b.ForEach(func(k, v []byte) error {
			if string(v) == guestID {
				got, found = binary.BigEndian.Uint32(k), true
			}
			return nil
		})
		if err != nil || found {
			return err
		}
		for i := uint32(0); i <= max; i++ {
			if b.Get(idxKey(i)) == nil {
				got = i
				return b.Put(idxKey(i), []byte(guestID))
			}
		}
		return errors.New("no free guest address in the host range")
	})
	return got, err
}

// ReleaseIndex frees whatever index guestID holds.
func (d *DB) ReleaseIndex(guestID string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketIPs)
		var keys [][]byte
		err := b.ForEach(func(k, v []byte) error {
			if string(v) == guestID {
				keys = append(keys, append([]byte(nil), k...))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetCommand reads an idempotency record.
func (d *DB) GetCommand(id string) (*Command, error) {
	var c *Command
	err := d.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketCommands).Get([]byte(id))
		if v == nil {
			return ErrNotFound
		}
		c = &Command{}
		return json.Unmarshal(v, c)
	})
	return c, err
}

// StartCommand records c as started unless a record exists, in which case
// the existing record is returned and nothing is written.
func (d *DB) StartCommand(c *Command) (*Command, error) {
	var existing *Command
	err := d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCommands)
		if v := b.Get([]byte(c.CommandID)); v != nil {
			existing = &Command{}
			return json.Unmarshal(v, existing)
		}
		c.Status = "started"
		c.StartedAt = time.Now().UTC()
		v, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return b.Put([]byte(c.CommandID), v)
	})
	return existing, err
}

// RestartCommand marks a started record as started again (a replay after a
// crash), keeping its original start time.
func (d *DB) RestartCommand(id string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCommands)
		v := b.Get([]byte(id))
		if v == nil {
			return ErrNotFound
		}
		c := &Command{}
		if err := json.Unmarshal(v, c); err != nil {
			return err
		}
		c.Status = "started"
		nv, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), nv)
	})
}

// FinishCommand stores the result and marks the record done.
func (d *DB) FinishCommand(id string, result []byte) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCommands)
		v := b.Get([]byte(id))
		if v == nil {
			return ErrNotFound
		}
		c := &Command{}
		if err := json.Unmarshal(v, c); err != nil {
			return err
		}
		c.Status, c.DoneAt, c.Result = "done", time.Now().UTC(), result
		nv, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), nv)
	})
}

// ListCommands returns every record.
func (d *DB) ListCommands() ([]*Command, error) {
	var out []*Command
	err := d.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketCommands).ForEach(func(_, v []byte) error {
			c := &Command{}
			if err := json.Unmarshal(v, c); err != nil {
				return err
			}
			out = append(out, c)
			return nil
		})
	})
	return out, err
}

// PruneCommands deletes done records finished before cutoff.
func (d *DB) PruneCommands(cutoff time.Time) (int, error) {
	n := 0
	err := d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCommands)
		var del [][]byte
		err := b.ForEach(func(k, v []byte) error {
			c := &Command{}
			if err := json.Unmarshal(v, c); err != nil {
				return err
			}
			if c.Status == "done" && c.DoneAt.Before(cutoff) {
				del = append(del, append([]byte(nil), k...))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range del {
			if err := b.Delete(k); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// Draining reports the host drain flag.
func (d *DB) Draining() (bool, error) {
	var v bool
	err := d.db.View(func(tx *bolt.Tx) error {
		v = string(tx.Bucket(bucketMeta).Get(keyDraining)) == "1"
		return nil
	})
	return v, err
}

// SetDraining sets the host drain flag.
func (d *DB) SetDraining(on bool) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		v := "0"
		if on {
			v = "1"
		}
		return tx.Bucket(bucketMeta).Put(keyDraining, []byte(v))
	})
}

// HostBootID is the boot id the last Reconcile recorded, "" before the
// first (DECISIONS I-645).
func (d *DB) HostBootID() (string, error) {
	var v string
	err := d.db.View(func(tx *bolt.Tx) error {
		v = string(tx.Bucket(bucketMeta).Get(keyHostBootID))
		return nil
	})
	return v, err
}

// SetHostBootID records the boot id Reconcile ran under.
func (d *DB) SetHostBootID(id string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketMeta).Put(keyHostBootID, []byte(id))
	})
}

// HostdStoppedAt is when hostd last stopped gracefully, zero when it has
// not since the last Reconcile cleared it.
func (d *DB) HostdStoppedAt() (time.Time, error) {
	var t time.Time
	err := d.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketMeta).Get(keyHostdStoppedAt)
		if len(v) == 0 {
			return nil
		}
		return t.UnmarshalText(v)
	})
	return t, err
}

// SetHostdStoppedAt records when hostd stopped; the zero time clears it.
func (d *DB) SetHostdStoppedAt(t time.Time) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		if t.IsZero() {
			return tx.Bucket(bucketMeta).Delete(keyHostdStoppedAt)
		}
		v, err := t.UTC().MarshalText()
		if err != nil {
			return err
		}
		return tx.Bucket(bucketMeta).Put(keyHostdStoppedAt, v)
	})
}

// Snapshot is the JSON form used by `hostd state export` and import.
type Snapshot struct {
	SchemaVersion int        `json:"schema_version"`
	Draining      bool       `json:"draining"`
	Guests        []*Guest   `json:"guests"`
	Commands      []*Command `json:"commands"`
}

// Export writes the whole store as JSON an older hostd can import.
func (d *DB) Export(w io.Writer) error {
	s := Snapshot{SchemaVersion: SchemaVersion}
	var err error
	if s.Draining, err = d.Draining(); err != nil {
		return err
	}
	if s.Guests, err = d.ListGuests(); err != nil {
		return err
	}
	if s.Commands, err = d.ListCommands(); err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// Import replaces the store's contents with a Snapshot.
func (d *DB) Import(r io.Reader) error {
	var s Snapshot
	if err := json.NewDecoder(r).Decode(&s); err != nil {
		return fmt.Errorf("decode snapshot: %w", err)
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketGuests, bucketIPs, bucketCommands} {
			if err := tx.DeleteBucket(b); err != nil {
				return err
			}
			if _, err := tx.CreateBucket(b); err != nil {
				return err
			}
		}
		gb, ib, cb := tx.Bucket(bucketGuests), tx.Bucket(bucketIPs), tx.Bucket(bucketCommands)
		for _, g := range s.Guests {
			v, err := json.Marshal(g)
			if err != nil {
				return err
			}
			if err := gb.Put([]byte(g.GuestID), v); err != nil {
				return err
			}
			if err := ib.Put(idxKey(g.IPIndex), []byte(g.GuestID)); err != nil {
				return err
			}
		}
		for _, c := range s.Commands {
			v, err := json.Marshal(c)
			if err != nil {
				return err
			}
			if err := cb.Put([]byte(c.CommandID), v); err != nil {
				return err
			}
		}
		dr := "0"
		if s.Draining {
			dr = "1"
		}
		return tx.Bucket(bucketMeta).Put(keyDraining, []byte(dr))
	})
}

// ClaimIndex reserves a specific index for guestID (rebuild from disk).
func (d *DB) ClaimIndex(guestID string, idx uint32) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketIPs)
		if v := b.Get(idxKey(idx)); v != nil && string(v) != guestID {
			return fmt.Errorf("index %d held by %s", idx, string(v))
		}
		return b.Put(idxKey(idx), []byte(guestID))
	})
}

// PutBaseImage writes an image cache record.
func (d *DB) PutBaseImage(r *BaseImage) error {
	v, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketImages).Put([]byte(r.Key), v)
	})
}

// GetBaseImage reads one image cache record; ErrNotFound when absent.
func (d *DB) GetBaseImage(key string) (*BaseImage, error) {
	var r *BaseImage
	err := d.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketImages).Get([]byte(key))
		if v == nil {
			return ErrNotFound
		}
		r = &BaseImage{}
		return json.Unmarshal(v, r)
	})
	return r, err
}

// DeleteBaseImage removes an image cache record; a missing one is fine.
func (d *DB) DeleteBaseImage(key string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketImages).Delete([]byte(key))
	})
}

// ListBaseImages returns every image cache record.
func (d *DB) ListBaseImages() ([]*BaseImage, error) {
	var out []*BaseImage
	err := d.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketImages).ForEach(func(_, v []byte) error {
			r := &BaseImage{}
			if err := json.Unmarshal(v, r); err != nil {
				return err
			}
			out = append(out, r)
			return nil
		})
	})
	return out, err
}

// GetWorkspaceBinary reads the persisted workspace hot-swap target;
// returns ErrNotFound when none is stored.
func (d *DB) GetWorkspaceBinary() (*WorkspaceBinary, error) {
	var w *WorkspaceBinary
	err := d.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketMeta).Get(keyWorkspaceBinary)
		if len(v) == 0 {
			return ErrNotFound
		}
		w = &WorkspaceBinary{}
		return json.Unmarshal(v, w)
	})
	return w, err
}

// PutWorkspaceBinary persists the verified workspace hot-swap target.
func (d *DB) PutWorkspaceBinary(w *WorkspaceBinary) error {
	if w == nil {
		return d.DeleteWorkspaceBinary()
	}
	if w.UpdatedAt.IsZero() {
		w.UpdatedAt = time.Now().UTC()
	}
	v, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketMeta).Put(keyWorkspaceBinary, v)
	})
}

// DeleteWorkspaceBinary clears the persisted workspace hot-swap target.
func (d *DB) DeleteWorkspaceBinary() error {
	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketMeta).Delete(keyWorkspaceBinary)
	})
}

// GetLayer reads one value of the layer bucket into v; ErrNotFound when
// there is none.
func (d *DB) GetLayer(key string, v any) error {
	return d.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLayer)
		if b == nil {
			return ErrNotFound
		}
		raw := b.Get([]byte(key))
		if raw == nil {
			return ErrNotFound
		}
		return json.Unmarshal(raw, v)
	})
}

// PutLayer writes one value of the layer bucket; nil removes it.
func (d *DB) PutLayer(key string, v any) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketLayer)
		if err != nil {
			return err
		}
		if v == nil {
			return b.Delete([]byte(key))
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), raw)
	})
}
