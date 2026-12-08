package identity_test

import (
	"testing"

	"github.com/rebornace/baize/internal/identity"
)

func TestCaptureLoginIdentityLatestIsDefault(t *testing.T) {
	first := identity.CaptureLoginIdentity(nil, identity.CaptureConfig{DefaultScheme: "Basic"}, "anxuadmin_login_create",
		map[string]string{"Cookie": "sessionid=weak"}, "session", "session", nil)
	if first.Scheme != "cookie" || !first.IsDefault || first.Label != "admin-session" || first.Subject != "cookie:weak" {
		t.Fatalf("first=%+v", first)
	}
	secondCookie := identity.CaptureLoginIdentity([]identity.Identity{first}, identity.CaptureConfig{DefaultScheme: "Basic"}, "anxuadmin_login_create",
		map[string]string{"Cookie": "sessionid=strong"}, "session", "session", nil)
	if secondCookie.Subject != "cookie:strong" || !secondCookie.IsDefault {
		t.Fatalf("second admin session must stay distinct: %+v", secondCookie)
	}
	third := identity.CaptureLoginIdentity([]identity.Identity{first, secondCookie}, identity.CaptureConfig{DefaultScheme: "bearer"}, "mobile_login_create",
		map[string]string{"Authorization": "Bearer tok"}, "u1", "u1", nil)
	if !third.IsDefault || third.Scheme != "bearer" {
		t.Fatalf("latest login should be default: %+v", third)
	}
}
