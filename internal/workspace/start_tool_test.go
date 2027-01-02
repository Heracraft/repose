package workspace

import (
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/relaymcp"
)

// A thread is told to call only what this machine's repose-mcp has. A machine
// on an older base has another tool for starting an agent.
func TestAgentsHearOnlyOfToolsTheMachineHas(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	named := regexp.MustCompile(`\b(agents?_[a-z]+|delegate_[a-z]+|manage_[a-z]+)\b`)
	var tool startTool
	type tc struct {
		extra     string
		hasManage bool
	}
	cases := []tc{
		{extra: relaymcp.ToolDelegate, hasManage: true},
		{extra: relaymcp.ToolDelegate, hasManage: false},
		{extra: relaymcp.ToolSpawn, hasManage: false},
		{extra: "", hasManage: false},
	}
	for i, c := range cases {
		have := map[string]bool{relaymcp.ToolList: true, relaymcp.ToolSend: true, relaymcp.ToolWait: true, c.extra: true}
		toolsJSON := `[{"name":"agents_list"},{"name":"agent_send"},{"name":"agent_wait"},{"name":"` + c.extra + `"}`
		if c.hasManage {
			have[relaymcp.ToolManageSubagent] = true
			toolsJSON += `,{"name":"manage_subagent"}`
		}
		toolsJSON += `]`
		list := `{"jsonrpc":"2.0","id":1,"result":{"tools":` + toolsJSON + `}}`
		// The program changes under a daemon that runs, as an update does it.
		file := writeFakeExecutable(t, bin, "repose-mcp", "#!/bin/sh\n[ \"$1\" = relay ] && cat >/dev/null && echo '"+list+"'\n")
		if err := os.Chtimes(file, time.Time{}, time.Unix(int64(1000+i), 0)); err != nil {
			t.Fatal(err)
		}
		if got := tool.find(); got != c.extra {
			t.Fatalf("found %q, want %q", got, c.extra)
		}
		if got := tool.hasManageSubagent(); got != c.hasManage {
			t.Fatalf("hasManageSubagent = %v, want %v", got, c.hasManage)
		}
		text := surfaceHintWithCaps(tool.known(), tool.hasManageSubagent()) + goalBrief("repose-workspace goal", "thr", tool.known(), nil)
		for _, name := range named.FindAllString(text, -1) {
			if !have[name] {
				t.Errorf("a machine with %+v hears of %s", c, name)
			}
		}
	}
}
