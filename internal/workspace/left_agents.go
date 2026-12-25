package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The Workspace service keeps the programs an agent started when its daemon
// ends (KillMode=process, DECISIONS I-2671), so systemd no longer ends the
// agents either. An agent whose daemon was killed goes on with its turn, with
// nobody to show it or to ask. The daemon therefore writes down each agent it
// starts, and the next one ends those before it does anything else.
var leftAgents struct {
	mu  sync.Mutex
	dir string // empty: nothing is written down
}

const leftAgentsGrace = 3 * time.Second

// EndLeftAgents ends the agents an earlier daemon wrote down in dir and returns
// how many it found. From then on this process writes its own there.
func EndLeftAgents(dir string) (int, error) {
	leftAgents.mu.Lock()
	defer leftAgents.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	leftAgents.dir = dir
	var left []int
	for pgid, rec := range agentRecords(dir) {
		if rec.held {
			continue
		}
		// The agent's own process group, and SIGKILL: Claude Code told to stop
		// ends the servers it runs for the person first.
		if agentGroupAlive(pgid, rec.start) && syscall.Kill(-pgid, syscall.SIGKILL) == nil {
			left = append(left, pgid)
		}
	}
	// A thread resumes its session as soon as this returns, and two agents
	// must not write to one.
	for deadline := time.Now().Add(leftAgentsGrace); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		alive := false
		for _, pgid := range left {
			alive = alive || syscall.Kill(-pgid, 0) == nil
		}
		if !alive {
			break
		}
	}
	pruneAgentRecords(dir)
	return len(left), nil
}

// startAgent starts cmd, the leader of its own process group, and writes it
// down for the next daemon.
func startAgent(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	leftAgents.mu.Lock()
	defer leftAgents.mu.Unlock()
	if leftAgents.dir == "" {
		return nil
	}
	pruneAgentRecords(leftAgents.dir)
	if start := processStart(cmd.Process.Pid); start != "" {
		_ = writeAgentRecord(leftAgents.dir, cmd.Process.Pid, agentRecord{start: start})
	}
	return nil
}

// agentRecord is one agent: a file named after its process group, with the
// leader's start time and, on a second line, "held" when another process than
// the daemon keeps the agent. The next daemon leaves a held one alone, and so
// does an older daemon put back over a newer one.
type agentRecord struct {
	start string
	held  bool
}

const agentHeldMark = "held"

// writeAgentRecord replaces the record in one step: a daemon killed in the
// middle must not leave a held agent without its mark.
func writeAgentRecord(dir string, pgid int, rec agentRecord) error {
	text := rec.start + "\n"
	if rec.held {
		text += agentHeldMark + "\n"
	}
	name := filepath.Join(dir, strconv.Itoa(pgid))
	if err := os.WriteFile(name+".new", []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(name+".new", name)
}

func pruneAgentRecords(dir string) {
	for pgid, rec := range agentRecords(dir) {
		if !agentGroupAlive(pgid, rec.start) {
			_ = os.Remove(filepath.Join(dir, strconv.Itoa(pgid)))
		}
	}
}

// agentRecords maps each process group in dir to its record.
func agentRecords(dir string) map[int]agentRecord {
	entries, _ := os.ReadDir(dir)
	out := make(map[int]agentRecord, len(entries))
	for _, e := range entries {
		pgid, err := strconv.Atoi(e.Name())
		if err != nil || pgid <= 1 {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			start, mark, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
			out[pgid] = agentRecord{start: start, held: mark == agentHeldMark}
		}
	}
	return out
}

// agentGroupAlive reports whether the group is still the one written down. The
// kernel gives a group's number to nobody while the group has a member, so a
// leader that is gone leaves it ours, and a leader that started at another time
// is somebody else's program.
func agentGroupAlive(pgid int, start string) bool {
	if syscall.Kill(-pgid, 0) != nil {
		return false
	}
	now := processStart(pgid)
	return now == "" || now == start
}

// processStart is when pid started, in ticks since the boot, or "".
func processStart(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	// The name in parentheses can hold spaces and parentheses.
	fields := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
