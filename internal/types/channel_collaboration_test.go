package types

import (
	"context"
	"testing"
)

func TestChannelCollaborationCapabilityIsDetached(t *testing.T) {
	parent := context.Background()
	input := &ChannelCollaboration{ChannelID: "original", SessionID: "turn"}
	ctx := WithChannelCollaboration(parent, input)
	input.ChannelID = "overwritten"
	first := ChannelCollaborationFromContext(ctx)
	if first == nil || first.ChannelID != "original" {
		t.Fatal("channel admission retained mutable input")
	}
	first.SessionID = "other"
	if got := ChannelCollaborationFromContext(ctx); got.SessionID != "turn" {
		t.Fatal("later callers inherited a mutated capability")
	}
	if ChannelCollaborationFromContext(parent) != nil ||
		ChannelCollaborationFromContext(WithChannelCollaboration(ctx, nil)) != nil {
		t.Fatal("unexpected capability outside the admitted turn")
	}
}

func TestChannelCollaborationTaskPublic(t *testing.T) {
	label := func(name string) string {
		if name == "research" {
			return "Research"
		}
		return ""
	}
	task := ChannelCollaborationTask{
		ID: "worker", RunID: "run", Name: "research", Role: "private instructions", Status: "running",
		Started: true, Phase: "tool_running", ToolName: "search_knowledge",
	}
	got := task.Public(label)
	if got.Role != "Research" || got.Name != task.Name || got.Status != task.Status || !got.Started ||
		got.ToolName != task.ToolName || got.Phase != task.Phase || got.RunID != task.RunID {
		t.Fatalf("approved status lost its public projection: %+v", got)
	}
	if got := task.Public(nil); got.Name != "" || got.Role != "" {
		t.Fatal("channel without an approved catalogue published a role")
	}
	task.Name, task.ToolName, task.Status, task.Phase = "free text", "private_operation", "raw error", "raw thought"
	if got := task.Public(label); got.Name != "" || got.Role != "" || got.ToolName != "" ||
		got.Status != "" || got.Phase != "" {
		t.Fatalf("unapproved model fields escaped: %+v", got)
	}
}
