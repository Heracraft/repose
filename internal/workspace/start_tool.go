package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/relaymcp"
)

const startToolTimeout = 5 * time.Second

// startTool is the relay tool that starts another agent on this machine. The
// daemon is newer than the base it runs on, so it asks the machine's own
// repose-mcp and never assumes its own names (DECISIONS I-2704).
type startTool struct {
	mu   sync.Mutex
	from string // the program that gave name
	name atomic.Pointer[string]
}

// known is the answer so far, "" when nobody asked yet or there is none.
func (t *startTool) known() string {
	if name := t.name.Load(); name != nil {
		return *name
	}
	return ""
}

// find asks when it has not, or when the program changed since. A program that
// does not answer is asked again at the next turn.
func (t *startTool) find() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	path, err := exec.LookPath("repose-mcp")
	if err != nil {
		t.from = ""
		t.name.Store(new(string))
		return ""
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		if st, err := os.Stat(real); err == nil {
			from := fmt.Sprint(real, st.Size(), st.ModTime().UnixNano())
			if from == t.from {
				return t.known()
			}
			if name, err := askStartTool(path); err == nil {
				t.from = from
				t.name.Store(&name)
			}
		}
	}
	return t.known()
}

func askStartTool(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "relay")
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	var reply struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return "", err
	}
	have := map[string]bool{}
	for _, tool := range reply.Result.Tools {
		have[tool.Name] = true
	}
	for _, name := range []string{relaymcp.ToolDelegate, relaymcp.ToolSpawn} {
		if have[name] {
			return name, nil
		}
	}
	return "", nil
}
