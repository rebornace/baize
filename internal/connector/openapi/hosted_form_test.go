package openapi

import (
	"testing"

	"github.com/rebornace/baize/internal/hostedlogin"
	"github.com/rebornace/baize/internal/store"
)

func TestApplyHostedLoginFormBodiesForcesForm(t *testing.T) {
	routes := []ToolRoute{{
		Name:        "anxuadmin_login_create",
		Method:      "POST",
		Path:        "/anxuadmin/login",
		BodyKind:    "object",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
	hosted := store.HostedLoginConfig{
		Enabled: true,
		Methods: []store.HostedLoginMethod{{
			ID:        "tool-anxuadmin_login_create",
			Mode:      hostedlogin.ModePasswordForm,
			LoginTool: "anxuadmin_login_create",
			Fields: []store.HostedLoginField{
				{Name: "phone", Label: "账号/手机号", Input: "text", Arg: "phone"},
				{Name: "password", Label: "密码", Input: "password", Arg: "password"},
			},
		}},
	}
	got := ApplyHostedLoginFormBodies(routes, hosted)
	if got[0].BodyKind != "form" {
		t.Fatalf("BodyKind=%q want form", got[0].BodyKind)
	}
	props, _ := got[0].InputSchema["properties"].(map[string]any)
	if props["phone"] == nil || props["password"] == nil {
		t.Fatalf("schema props=%v", props)
	}
	// Original slice must stay unchanged.
	if routes[0].BodyKind != "object" {
		t.Fatalf("input mutated: %q", routes[0].BodyKind)
	}
}

func TestApplyHostedLoginFormBodiesNoopWhenDisabled(t *testing.T) {
	routes := []ToolRoute{{Name: "anxuadmin_login_create", BodyKind: "object"}}
	got := ApplyHostedLoginFormBodies(routes, store.HostedLoginConfig{
		Enabled: false,
		Methods: []store.HostedLoginMethod{{
			Mode: hostedlogin.ModePasswordForm, LoginTool: "anxuadmin_login_create",
			Fields: []store.HostedLoginField{{Arg: "phone"}, {Arg: "password", Input: "password"}},
		}},
	})
	if got[0].BodyKind != "object" {
		t.Fatalf("BodyKind=%q", got[0].BodyKind)
	}
}
