package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTheNextDaemonEndsTheAgentsAndNotTheirServers(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() { leftAgents.dir = "" })
	if _, err := EndLeftAgents(dir); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "server")
	agent := exec.Command("sh", "-c", `setsid sh -c 'echo $$ > "$1.new"; mv "$1.new" "$1"; exec sleep 60' sh "$1" & sleep 60`, "sh", pidFile)
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := startAgent(agent); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = agent.Wait(); close(ended) }()
	var server int
	for i := 0; server == 0 && i < 500; i++ {
		b, _ := os.ReadFile(pidFile)
		server, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		time.Sleep(10 * time.Millisecond)
	}
	if server == 0 {
		t.Fatal("the agent's server did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(server, syscall.SIGKILL) })

	// A record of a process that ended, whose number a program of the person
	// has now.
	person := exec.Command("sleep", "60")
	person.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := person.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = person.Process.Kill(); _ = person.Wait() })
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(person.Process.Pid)), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// An agent that another process holds.
	held := exec.Command("sleep", "60")
	held.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Process.Kill(); _ = held.Wait() })
	if err := writeAgentRecord(dir, held.Process.Pid, agentRecord{start: processStart(held.Process.Pid), held: true}); err != nil {
		t.Fatal(err)
	}

	left, err := EndLeftAgents(dir)
	if err != nil || left != 1 {
		t.Fatalf("ended %d agents (%v), want 1", left, err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent still runs")
	}
	if syscall.Kill(server, 0) != nil {
		t.Error("the agent's server ended with it")
	}
	if processState(person.Process.Pid) == "Z" {
		t.Error("a program that has the number of an old agent was ended")
	}
	if records := agentRecords(dir); len(records) != 1 || !records[held.Process.Pid].held {
		t.Errorf("records left: %v, want the held one", records)
	}
	if processState(held.Process.Pid) == "Z" {
		t.Error("an agent that another process holds was ended")
	}
}

// processState is the letter /proc gives; an ended child nobody waited for is
// Z, and still takes signals.
func processState(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	fields := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
