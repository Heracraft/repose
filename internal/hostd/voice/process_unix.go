//go:build unix

package voice

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func defaultDiskFree(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)
	return st.Bavail * bsize, st.Blocks * bsize, nil
}

type execProcess struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	baseURL    string
	token      string
	apiVersion int

	waitOnce sync.Once
	waitErr  error
	done     chan struct{}
}

func (p *execProcess) Endpoint() (string, string, int) {
	return p.baseURL, p.token, p.apiVersion
}

func (p *execProcess) Wait() error {
	<-p.done
	return p.waitErr
}

func (p *execProcess) Stop() error {
	// Closing stdin releases Hex's embedded stdin lease for a clean shutdown.
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(3 * time.Second):
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(2 * time.Second):
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	<-p.done
	return nil
}

type hexStartupLine struct {
	Type       string `json:"type"`
	URL        string `json:"url"`
	Port       int    `json:"port"`
	Token      string `json:"token"`
	APIVersion any    `json:"apiVersion"`
}

func parseAPIVersion(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n := 0
		for _, c := range strings.TrimSpace(x) {
			if c < '0' || c > '9' {
				return -1
			}
			n = n*10 + int(c-'0')
		}
		if strings.TrimSpace(x) == "" {
			return 0
		}
		return n
	default:
		return 0
	}
}

func defaultStartProcess(ctx context.Context, binPath string, env []string, uid, gid int) (Process, error) {
	cmd := exec.Command(binPath, "service", "--embedded")
	cmd.Env = env
	if os.Getuid() == 0 && uid > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: uint32(uid),
				Gid: uint32(gid),
			},
		}
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	// Discard stderr into a bounded reader so Hex never blocks on a full pipe.
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}

	go func() { _, _ = io.Copy(io.Discard, stderr) }()

	readyCh := make(chan hexStartupLine, 1)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 256*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "{") {
				continue
			}
			var info hexStartupLine
			if json.Unmarshal([]byte(line), &info) == nil && (info.URL != "" || info.Port > 0) && info.Token != "" {
				if info.URL == "" {
					info.URL = fmt.Sprintf("http://127.0.0.1:%d", info.Port)
				}
				readyCh <- info
				// Keep draining stdout so Hex never blocks on log writes.
				_, _ = io.Copy(io.Discard, stdout)
				return
			}
		}
		if serr := sc.Err(); serr != nil {
			errCh <- serr
		} else {
			errCh <- errors.New("hex exited before publishing embedded endpoint")
		}
	}()

	done := make(chan struct{})
	ep := &execProcess{cmd: cmd, stdin: stdin, done: done}
	go func() {
		ep.waitOnce.Do(func() {
			ep.waitErr = cmd.Wait()
			close(done)
		})
	}()

	select {
	case info := <-readyCh:
		ep.baseURL = strings.TrimRight(info.URL, "/")
		ep.token = info.Token
		ep.apiVersion = parseAPIVersion(info.APIVersion)
		return ep, nil
	case err := <-errCh:
		_ = ep.Stop()
		return nil, err
	case <-done:
		return nil, fmt.Errorf("hex exited during startup: %v", ep.waitErr)
	case <-ctx.Done():
		_ = ep.Stop()
		return nil, ctx.Err()
	}
}
