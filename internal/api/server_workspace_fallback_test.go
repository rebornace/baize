package api

import (
	"context"
	"testing"

	"github.com/rebornace/baize/internal/controlplane"
	"github.com/rebornace/baize/internal/conversation"
)

func TestPrepareConversationMetaFallsBackToDefaultWorkspace(t *testing.T) {
	srv := gateServer(t, "op", "adm")
	ms := conversation.NewMemoryStore()
	srv.Messages = ms

	ctx := controlplane.WithRole(context.Background(), controlplane.RoleAdmin)
	if err := srv.prepareConversationMeta(ctx, "c-new", "ws_deleted_elsewhere"); err != nil {
		t.Fatalf("prepareConversationMeta: %v", err)
	}
	meta, err := ms.GetMeta("c-new")
	if err != nil {
		t.Fatal(err)
	}
	if meta.WorkspaceID != conversation.DefaultWorkspaceID {
		t.Fatalf("WorkspaceID=%q, want %q", meta.WorkspaceID, conversation.DefaultWorkspaceID)
	}
}
