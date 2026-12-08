package connector

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rebornace/baize/internal/authresolve"
	"github.com/rebornace/baize/internal/connector/openapi"
	"github.com/rebornace/baize/internal/identity"
	"github.com/rebornace/baize/internal/tool"
)

func TestOpenAPIIdentityFailoverUsesStrongerAccount(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		cookie := r.Header.Get("Cookie")
		switch cookie {
		case "sessionid=weak":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"未登录"}`)
		case "sessionid=strong":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"unauthorized"}`)
		}
	}))
	t.Cleanup(srv.Close)

	ids := identity.NewMemoryStore()
	weakID, err := ids.Upsert(identity.Scope("conv1"), identity.Identity{
		Label: "weak", Scheme: "cookie", Subject: "cookie:weak", IsDefault: true,
		CredentialHeaders: map[string]string{"Cookie": "sessionid=weak"},
		Source:            identity.SourceLoginCapture,
	})
	if err != nil {
		t.Fatal(err)
	}
	strongID, err := ids.Upsert(identity.Scope("conv1"), identity.Identity{
		Label: "strong", Scheme: "cookie", Subject: "cookie:strong",
		CredentialHeaders: map[string]string{"Cookie": "sessionid=strong"},
		Source:            identity.SourceLoginCapture,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = weakID

	inv := &openapi.Invoker{
		BaseURL: srv.URL,
		Tools: []openapi.ToolRoute{{
			Name:     "anxuadmin_questionnaire_create",
			Method:   http.MethodPost,
			Path:     "/anxuadmin/questionnaire/{team_id}/investigation/add",
			BodyKind: "form",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"team_id": map[string]any{"type": "string"},
					"name":    map[string]any{"type": "string"},
				},
			},
		}},
		HTTPClient: srv.Client(),
	}
	rctx := registerOneContext{
		reg:        tool.NewRegistry(),
		id:         "anxu",
		identities: ids,
		resolver:   authresolve.OpenAPISecurityResolver{},
		inv:        inv,
		capture:    identity.CaptureConfig{},
	}

	ctx := identity.WithConversationID(context.Background(), "conv1")
	content, isErr, err := invokeOpenAPIWithIdentityFailover(ctx, rctx, "anxuadmin_questionnaire_create", map[string]any{
		"team_id": "11", "name": "probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	if isErr {
		t.Fatalf("want success after failover, got %+v", content)
	}
	if hits.Load() < 2 {
		t.Fatalf("want weak then strong attempts, hits=%d", hits.Load())
	}
	if content["identity_failover"] != true {
		t.Fatalf("expected identity_failover annotation, got %+v", content)
	}
	if content["identity_id"] != strongID {
		t.Fatalf("identity_id=%v want %s", content["identity_id"], strongID)
	}
}
