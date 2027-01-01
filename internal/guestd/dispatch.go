package guestd

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/config"
	"github.com/heracraft/repose/internal/guestd/exec"
	"github.com/heracraft/repose/internal/guestd/questions"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/guestd/system"
	"github.com/heracraft/repose/internal/guestd/trigger"
	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/vsockrpc"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

// WindowSaveTimeout bounds repose-tmux-save before the poweroff.
const WindowSaveTimeout = 5 * time.Second

// ShutdownFlush is how long the poweroff waits after the response is written,
// so hostd sees the answer before the guest goes away.
const ShutdownFlush = 500 * time.Millisecond

// dispatch runs one request in its own goroutine under its own deadline and
// writes the response. Every request named in
// docs/interfaces/vsock-guestd.md has a case here.
func (s *Server) dispatch(ctx context.Context, conn *vsockrpc.Conn, id string, req *guestdv1.Request) {
	ctx, cancel := context.WithTimeout(ctx, s.deadlineFor(req))
	defer cancel()

	var resp *guestdv1.Response
	if am, isMenu := req.GetReq().(*guestdv1.Request_ApplyMenu); isMenu {
		resp = s.applyMenu(ctx, conn, id, am.ApplyMenu)
	} else {
		resp = s.handle(ctx, req)
	}
	env := &guestdv1.Envelope{RequestId: id, Body: &guestdv1.Envelope_Response{Response: resp}}
	if err := conn.Send(env); err != nil {
		s.log.Warn("could not write a response", "event", "ready", "reason", "write_error")
	}
}

// deadlineFor is the per-request-family deadline of
// docs/workstreams/04-guestd.md §5.
func (s *Server) deadlineFor(req *guestdv1.Request) time.Duration {
	switch r := req.GetReq().(type) {
	case *guestdv1.Request_Switch:
		d := s.cfg.SwitchTimeout
		if d <= 0 {
			d = system.DefaultTimeout
		}
		return d + time.Minute
	case *guestdv1.Request_Exec:
		d := time.Duration(r.Exec.GetTimeoutS()) * time.Second
		if d <= 0 {
			d = exec.DefaultTimeout
		}
		if d > exec.MaxTimeout {
			d = exec.MaxTimeout
		}
		return d + 10*time.Second
	case *guestdv1.Request_RegisterPaths:
		return BootDeadline
	case *guestdv1.Request_SetupProject:
		// An erofs guest's session unit waits on no Nix activation, so
		// its SetupProject is a file write and a unit start (DECISIONS
		// I-1474).
		if s.paths.Erofs {
			return DefaultDeadline
		}
		return BootDeadline
	case *guestdv1.Request_ApplyMenu:
		return config.Deadline
	default:
		return DefaultDeadline
	}
}

func (s *Server) handle(ctx context.Context, req *guestdv1.Request) *guestdv1.Response {
	switch r := req.GetReq().(type) {
	case *guestdv1.Request_Ping:
		s.relaysSecret.Store(slices.Contains(r.Ping.GetFeatures(), FeatureQuestionSecret))
		s.relaysConnectors.Store(slices.Contains(r.Ping.GetFeatures(), FeatureConnectors))
		clockSet := false
		if ns := r.Ping.GetClockUnixNs(); ns > 0 {
			step := s.cfg.StepClock
			if step == nil {
				step = setSystemClock
			}
			if err := step(ns); err != nil {
				s.log.Warn("guest clock step failed", "event", "guest_resting", "err", err.Error())
			} else {
				clockSet = true
				s.touchDesktopStamps(time.Unix(0, ns))
			}
		}
		res := &guestdv1.PingResult{
			Version:  ProtocolVersion,
			UptimeS:  s.uptimeSeconds(),
			BootId:   s.bootID,
			ClockSet: clockSet,
		}
		if s.paths.Erofs {
			// A machine with a layer has one updater: naming the swap would
			// let an older hostd replace one file of a release (I-2688).
			if res.LayerVersion = layer.RunningVersion(); res.LayerVersion == "" {
				res.Features = []string{workspaceupdate.FeatureWorkspaceSwap}
			}
			res.WorkspaceVersion, res.WorkspaceSha256 = s.workspace.Info()
		}
		return ok(&guestdv1.Response_Ping{Ping: res})

	case *guestdv1.Request_Freeze:
		return empty(s.freeze.Freeze())

	case *guestdv1.Request_Thaw:
		return empty(s.freeze.Thaw())

	case *guestdv1.Request_Switch:
		if s.paths.Erofs {
			return fail(errNixOnly("Switch"))
		}
		res, err := s.system.Switch(ctx, r.Switch.GetSystemClosure(), r.Switch.GetForceReboot(), r.Switch.GetRegistration())
		if err != nil {
			// The output is returned even on failure: it is the only thing
			// that tells the user why their config did not apply.
			if res != nil {
				return withResult(err, &guestdv1.Response_Switch{Switch: res})
			}
			return fail(err)
		}
		return ok(&guestdv1.Response_Switch{Switch: res})

	case *guestdv1.Request_GrowFs:
		res, err := s.fs.Grow(ctx)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_GrowFs{GrowFs: res})

	case *guestdv1.Request_WriteSecrets:
		return empty(s.secrets.Write(ctx, r.WriteSecrets.GetSecrets()))

	case *guestdv1.Request_WriteConnectors:
		err := s.conns.Write(ctx, r.WriteConnectors.GetConnectors())
		// A clone waiting for its credential tries again now: the set
		// may carry the grant of the machine's own repository (I-1968).
		s.project.NudgeClone()
		return empty(err)

	case *guestdv1.Request_SetPrincipals:
		return empty(s.ssh.Set(ctx, r.SetPrincipals.GetPrincipals()))

	case *guestdv1.Request_SetupProject:
		return empty(s.project.Setup(ctx, r.SetupProject))

	case *guestdv1.Request_Sample:
		res, err := s.sampler.Sample(ctx)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_Sample{Sample: res})

	case *guestdv1.Request_Exec:
		res, err := s.exec.Exec(ctx, r.Exec)
		if err != nil {
			if res != nil {
				return withResult(err, &guestdv1.Response_Exec{Exec: res})
			}
			return fail(err)
		}
		return ok(&guestdv1.Response_Exec{Exec: res})

	case *guestdv1.Request_Shutdown:
		return empty(s.shutdown(ctx, r.Shutdown.GetTimeoutS()))

	case *guestdv1.Request_RegisterPaths:
		if s.paths.Erofs {
			return fail(errNixOnly("RegisterPaths"))
		}
		return empty(s.system.RegisterPaths(ctx, r.RegisterPaths.GetRegistration()))

	case *guestdv1.Request_AnswerQuestion:
		return empty(s.answerQuestion(r.AnswerQuestion))

	case *guestdv1.Request_SetTriggers:
		s.setTriggers(r.SetTriggers)
		return empty(nil)

	case *guestdv1.Request_WriteTriggerPrompt:
		return empty(s.writeTriggerPrompt(r.WriteTriggerPrompt))

	case *guestdv1.Request_RunTrigger:
		res, err := s.runTrigger(ctx, r.RunTrigger)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_TriggerRun{TriggerRun: res})

	case *guestdv1.Request_SayToAgent:
		res, err := s.sayToAgent(ctx, r.SayToAgent)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_Say{Say: res})

	case *guestdv1.Request_StageWorkspaceBinary:
		res, err := s.workspace.Stage(ctx, r.StageWorkspaceBinary)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_StageWorkspaceBinary{StageWorkspaceBinary: res})

	case *guestdv1.Request_SwapWorkspaceBinary:
		res, err := s.workspace.Swap(ctx, r.SwapWorkspaceBinary)
		if err != nil {
			return fail(err)
		}
		return ok(&guestdv1.Response_SwapWorkspaceBinary{SwapWorkspaceBinary: res})

	case *guestdv1.Request_SetHostPorts:
		return empty(s.hostPorts.Set(r.SetHostPorts.GetPorts()))

	default:
		// An unknown request from a newer hostd. Saying so by code is what
		// lets hostd degrade per request (docs/workstreams/04-guestd.md §8).
		return fail(sysdep.Invalid("guestd protocol version %s does not know this request", ProtocolVersion))
	}
}

// errNixOnly is the answer of an erofs guest to a request only a Nix
// guest serves (DECISIONS I-1460). It answers at once and waits on
// nothing: there is no store to register into and no closure to switch.
func errNixOnly(req string) error {
	return sysdep.Unimplemented("%s is for Nix guests; this guest runs an erofs base", req)
}

// applyMenu serves ApplyMenu (DECISIONS I-1460, I-1476): each progress
// line goes to hostd as a Notify carrying the request's own id, written
// on this request's connection directly so that every line is ahead of
// the Response, and the Response's ApplyMenuProgress, done set, ends it.
// Lines are tenant content (package names) and are never logged.
func (s *Server) applyMenu(ctx context.Context, conn *vsockrpc.Conn, id string, m *guestdv1.ApplyMenu) *guestdv1.Response {
	if !s.paths.Erofs {
		err := sysdep.Unimplemented("ApplyMenu is for erofs guests; this guest is a Nix guest")
		return withResult(err, &guestdv1.Response_ApplyMenu{ApplyMenu: &guestdv1.ApplyMenuProgress{
			Line: err.Error(), Done: true, ErrorCode: sysdep.CodeUnimplemented,
		}})
	}
	progress := func(line string) {
		env := &guestdv1.Envelope{RequestId: id, Body: &guestdv1.Envelope_Notify{Notify: &guestdv1.Notify{
			N: &guestdv1.Notify_ApplyMenuProgress{ApplyMenuProgress: &guestdv1.ApplyMenuProgress{Line: line}},
		}}}
		// A hostd that went away misses the line; the apply goes on, and
		// the next ApplyMenu of the same menu answers from the result.
		_ = conn.Send(env)
	}
	// The keepalive (DECISIONS I-1558): an empty line at once and then
	// every interval until the apply ends, so hostd tells an apply that
	// is slow (a starved apt step may say nothing for minutes) from a
	// guestd that is gone, without a fixed limit on the apply's length.
	// It stops before the Response is written, so no line follows it.
	every := s.cfg.MenuKeepalive
	if every <= 0 {
		every = config.KeepaliveInterval
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			progress("")
			select {
			case <-stop:
				return
			case <-t.C:
			}
		}
	}()
	res := s.menu.Apply(ctx, m.GetMenu(), m.GetReplayAfterBaseUpgrade(), progress)
	close(stop)
	<-stopped
	result := &guestdv1.Response_ApplyMenu{ApplyMenu: res}
	if res.GetErrorCode() != "" {
		return withResult(sysdep.Errf(res.GetErrorCode(), "%s", res.GetLine()), result)
	}
	return ok(result)
}

// answerQuestion closes a question a repose-ask is waiting on, or, with
// status extended (DECISIONS I-1242), moves its deadline to expires_unix
// while the owner answers on the dashboard. The answer is tenant text; the
// log line carries the id and the status only.
func (s *Server) answerQuestion(a *guestdv1.AnswerQuestion) error {
	var err error
	if a.GetStatus() == questions.StatusExtended {
		if a.GetExpiresUnix() <= 0 {
			return sysdep.Invalid("status extended needs expires_unix")
		}
		err = s.asks.Extend(a.GetQuestionId(), time.Unix(a.GetExpiresUnix(), 0))
	} else {
		err = s.asks.Answer(a.GetQuestionId(), a.GetStatus(), a.GetAnswer())
	}
	switch {
	case errors.Is(err, questions.ErrNotFound):
		return sysdep.NotFound("no question %s in this guest", a.GetQuestionId())
	case errors.Is(err, questions.ErrInvalid):
		return sysdep.Invalid("%v", err)
	case err != nil:
		return err
	}
	if a.GetStatus() == questions.StatusExtended {
		s.log.Info("agent question held open", "event", "agent_question", "question_id", a.GetQuestionId(), "status", a.GetStatus())
		return nil
	}
	s.log.Info("agent question closed", "event", "agent_question", "question_id", a.GetQuestionId(), "status", a.GetStatus())
	return nil
}

// sayToAgent types a message the owner sent into the agent's own
// terminal, the moment the agent is at its prompt and not before
// (DECISIONS I-1144). The message is tenant content: the log line
// carries the window and the outcome, never a word of it.
func (s *Server) sayToAgent(ctx context.Context, m *guestdv1.SayToAgent) (*guestdv1.SayResult, error) {
	out, err := s.watcher.Say(ctx, sample.SayRequest{
		ID:        m.GetSayId(),
		Window:    m.GetWindow(),
		Text:      m.GetText(),
		Sender:    m.GetSender(),
		FromOwner: m.GetFromOwner(),
	})
	if err != nil {
		return nil, err
	}
	s.log.Info("message for an agent", "event", "agent_prompted",
		"window", out.Window, "state", out.State, "replaced", out.Replaced)
	return &guestdv1.SayResult{State: out.State, Window: out.Window, Replaced: out.Replaced}, nil
}

// setTriggers takes the project's whole trigger set (DECISIONS I-1248).
// It is a state the api owns: kept in memory only, and sent again on
// every start, so a guest that lost it comes back with it.
func (s *Server) setTriggers(m *guestdv1.SetTriggers) {
	set := make([]trigger.Trigger, 0, len(m.GetTriggers()))
	for _, t := range m.GetTriggers() {
		set = append(set, trigger.Trigger{
			Name: t.GetName(), Kind: t.GetKind(), PromptPath: t.GetPromptPath(),
			Workdir: t.GetWorkdir(), Agent: t.GetAgent(), TimeoutS: t.GetTimeoutS(),
			Concurrency: t.GetConcurrency(), Gate: t.GetGate(), Dedupe: t.GetDedupe(),
			Enabled: t.GetEnabled(), Headless: t.GetHeadless(),
		})
	}
	s.triggers.SetTriggers(set)
	if m.AgentRelay != nil {
		// The relay's switch rides with the set (I-1786).
		if err := s.project.SetRelay(m.GetAgentRelay()); err != nil {
			s.log.Warn("agent relay switch not written", "event", "agent_relay_set", "error_code", sysdep.CodeOf(err))
		}
	}
}

// writeTriggerPrompt writes a trigger's prompt into the machine as dev
// (DECISIONS I-1266). It is what the dashboard's own form does in place
// of the SSH `repose triggers add -p` writes over: the api carries the
// text and keeps none of it, and the file is dev's, under the trigger's
// own workdir.
func (s *Server) writeTriggerPrompt(m *guestdv1.WriteTriggerPrompt) error {
	return s.triggers.WritePrompt(m.GetTrigger(), m.GetWorkdir(), m.GetPromptPath(), m.GetText())
}

// runTrigger fires one now (DECISIONS I-1252, I-1256). A repeat for a
// run already started is answered with that run's state and starts no
// second agent: the api sends the run's id as the command id.
func (s *Server) runTrigger(ctx context.Context, m *guestdv1.RunTrigger) (*guestdv1.TriggerRunResult, error) {
	res, err := s.triggers.Start(ctx, trigger.Request{
		Trigger: m.GetTrigger(), RunID: m.GetRunId(), Source: m.GetSource(),
		PayloadPath: m.GetPayloadPath(), PayloadRun: m.GetPayloadRun(), DryRun: m.GetDryRun(),
	})
	if errors.Is(err, trigger.ErrUnknown) {
		return nil, sysdep.NotFound("no trigger %q on this machine", m.GetTrigger())
	}
	if err != nil {
		return nil, err
	}
	return &guestdv1.TriggerRunResult{State: res.State, Window: res.Window, Reason: res.Reason}, nil
}

// shutdown powers the guest off after the response has been flushed.
func (s *Server) shutdown(ctx context.Context, timeoutS uint32) error {
	timeout := time.Duration(timeoutS) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if err := s.freeze.Close(); err != nil {
		return err
	}
	s.log.Info("shutting down", "event", "shutdown", "timeout_ms", timeout.Milliseconds())

	runner := s.cfg.Runner
	if runner == nil {
		runner = sysdep.ExecRunner{}
	}
	go func() {
		time.Sleep(ShutdownFlush)
		// The stop marker goes to disk before the save, so a save that
		// fails or is cut off by hostd's kill still leaves the record
		// that this boot was being stopped (DECISIONS I-646).
		if err := s.writeStopMarker(); err != nil {
			s.log.Warn("stop marker not written", "event", "shutdown")
		}
		// The tmux session's agent windows, recorded while every agent
		// still runs, come back at the next start (DECISIONS I-636). A
		// base without the script, or a herdr project, records nothing.
		saveCtx, cancelSave := context.WithTimeout(context.Background(), WindowSaveTimeout)
		if res, err := runner.Run(saveCtx, sysdep.RunSpec{
			Argv:      []string{"repose-tmux-save"},
			User:      "dev",
			Env:       sysdep.DevEnv(s.paths, "dev"),
			MaxOutput: 4 << 10,
		}); err != nil || res.ExitCode != 0 {
			s.log.Warn("agent windows not recorded", "event", "shutdown")
		}
		cancelSave()
		poweroffCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if _, err := runner.Run(poweroffCtx, sysdep.RunSpec{
			Argv:      []string{"systemctl", "poweroff"},
			MaxOutput: 4 << 10,
			Env:       sysdep.DevEnv(s.paths, "root"),
		}); err != nil {
			s.log.Error("poweroff failed", "event", "shutdown")
		}
	}()
	_ = ctx
	return nil
}

// writeStopMarker writes this boot's id to ~/.repose/stopped, dev's,
// synced with its folder. Nothing is written when the boot id is unknown.
func (s *Server) writeStopMarker() error {
	if s.bootID == "" {
		return nil
	}
	path := s.paths.StopMarker()
	uid, gid := sysdep.DevIdentity()
	if err := sysdep.WriteFileAtomic(path, []byte(s.bootID+"\n"), 0o644, uid, gid); err != nil {
		return err
	}
	return sysdep.SyncDir(filepath.Dir(path))
}

func ok(result any) *guestdv1.Response {
	resp := &guestdv1.Response{Ok: true}
	assign(resp, result)
	return resp
}

func empty(err error) *guestdv1.Response {
	if err != nil {
		return fail(err)
	}
	return &guestdv1.Response{Ok: true}
}

func fail(err error) *guestdv1.Response {
	return &guestdv1.Response{
		Ok:    false,
		Error: &guestdv1.Error{Code: sysdep.CodeOf(err), Message: err.Error()},
	}
}

func withResult(err error, result any) *guestdv1.Response {
	resp := fail(err)
	assign(resp, result)
	return resp
}

func assign(resp *guestdv1.Response, result any) {
	switch r := result.(type) {
	case *guestdv1.Response_Ping:
		resp.Result = r
	case *guestdv1.Response_Switch:
		resp.Result = r
	case *guestdv1.Response_GrowFs:
		resp.Result = r
	case *guestdv1.Response_Sample:
		resp.Result = r
	case *guestdv1.Response_Exec:
		resp.Result = r
	case *guestdv1.Response_Say:
		resp.Result = r
	case *guestdv1.Response_TriggerRun:
		// Missing until 2026-12-02: every RunTrigger answered ok with no
		// result, and hostd read the empty state as failed.
		resp.Result = r
	case *guestdv1.Response_ApplyMenu:
		resp.Result = r
	case *guestdv1.Response_StageWorkspaceBinary:
		resp.Result = r
	case *guestdv1.Response_SwapWorkspaceBinary:
		resp.Result = r
	}
}
