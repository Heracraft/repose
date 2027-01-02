package hostmgr

import (
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestKindCoversAllHostdCommands ensures every hostdv1.Command oneof variant
// has a non-"unknown" name in Kind so command_send logs never lose command
// visibility (DECISIONS I-2587).
func TestKindCoversAllHostdCommands(t *testing.T) {
	cases := []*hostdv1.Command{
		{Cmd: &hostdv1.Command_CreateGuest{}},
		{Cmd: &hostdv1.Command_StartGuest{}},
		{Cmd: &hostdv1.Command_StopGuest{}},
		{Cmd: &hostdv1.Command_DestroyGuest{}},
		{Cmd: &hostdv1.Command_ResizeVolume{}},
		{Cmd: &hostdv1.Command_Build{}},
		{Cmd: &hostdv1.Command_ApplyConfig{}},
		{Cmd: &hostdv1.Command_Snapshot{}},
		{Cmd: &hostdv1.Command_Restore{}},
		{Cmd: &hostdv1.Command_UpdateSecrets{}},
		{Cmd: &hostdv1.Command_SetPrincipals{}},
		{Cmd: &hostdv1.Command_Exec{}},
		{Cmd: &hostdv1.Command_Drain{}},
		{Cmd: &hostdv1.Command_AnswerQuestion{}},
		{Cmd: &hostdv1.Command_SayToAgent{}},
		{Cmd: &hostdv1.Command_PauseGuest{}},
		{Cmd: &hostdv1.Command_WakeGuest{}},
		{Cmd: &hostdv1.Command_SetBurst{}},
		{Cmd: &hostdv1.Command_SetTriggers{}},
		{Cmd: &hostdv1.Command_RunTrigger{}},
		{Cmd: &hostdv1.Command_WriteTriggerPrompt{}},
		{Cmd: &hostdv1.Command_DeleteSnapshot{}},
		{Cmd: &hostdv1.Command_RestartHost{}},
		{Cmd: &hostdv1.Command_StartAgent{}},
		{Cmd: &hostdv1.Command_UpdateConnectors{}},
		{Cmd: &hostdv1.Command_SetUpdateHold{}},
		{Cmd: &hostdv1.Command_SetWorkspaceBinary{}},
		{Cmd: &hostdv1.Command_SetLayer{}},
		{Cmd: &hostdv1.Command_SetAgentPacks{}},
		{Cmd: &hostdv1.Command_PrefetchBase{}},
		{Cmd: &hostdv1.Command_FreezeGuest{}},
		{Cmd: &hostdv1.Command_SetHostFreeze{}},
		{Cmd: &hostdv1.Command_SetHostVoice{}},
		{Cmd: &hostdv1.Command_VoiceWarm{}},
		{Cmd: &hostdv1.Command_VoiceTranscribe{}},
		{Cmd: &hostdv1.Command_SyncLocalEdge{}},
	}
	seen := make(map[string]bool, len(cases))
	for _, cmd := range cases {
		got := Kind(cmd)
		if got == "" || got == "unknown" {
			t.Errorf("Kind(%T) = %q, want concrete command name", cmd.Cmd, got)
		}
		if seen[got] {
			t.Errorf("duplicate Kind name %q for %T", got, cmd.Cmd)
		}
		seen[got] = true
	}
	// Verify count matches protobuf descriptor so adding a new Command oneof
	// without updating Kind() fails this test immediately.
	desc := (&hostdv1.Command{}).ProtoReflect().Descriptor().Oneofs().ByName("cmd")
	if desc == nil {
		t.Fatal("hostdv1.Command missing cmd oneof descriptor")
	}
	if got, want := len(cases), desc.Fields().Len(); got != want {
		t.Fatalf("TestKindCoversAllHostdCommands covers %d commands, proto defines %d; add the new Command_* to Kind() and this test", got, want)
	}
}
