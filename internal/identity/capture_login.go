package identity

import (
	"strings"
)

// CaptureLoginIdentity builds the identity row for a successful login tool
// result. Cookie sessions use scheme "cookie". The newest login becomes the
// workspace default; per-tool selection + auth failover decide which identity
// each call actually uses.
//
// Cookie subjects prefer the sessionid (or full cookie fingerprint) so two
// different admin sessions are kept as separate identities instead of merging.
func CaptureLoginIdentity(
	existing []Identity,
	cfg CaptureConfig,
	toolName string,
	headers map[string]string,
	label, subject string,
	claims map[string]any,
) Identity {
	scheme := strings.TrimSpace(cfg.DefaultScheme)
	if cookieHdr := strings.TrimSpace(headers["Cookie"]); cookieHdr != "" {
		scheme = "cookie"
		if subject == "" || subject == "session" || subject == label {
			if sid := cookieSessionSubject(cookieHdr); sid != "" {
				subject = sid
			}
		}
		if label == "" || label == "session" {
			label = LoginCaptureLabel(toolName, "admin-session")
		}
	} else if scheme == "" {
		scheme = "bearer"
	}
	if label == "" {
		label = LoginCaptureLabel(toolName, subject)
	}
	if subject == "" {
		subject = label
	}
	return Identity{
		Label:             label,
		Scheme:            scheme,
		Subject:           subject,
		CredentialHeaders: headers,
		Source:            SourceLoginCapture,
		ClaimsSummary:     claims,
		IsDefault:         true,
	}
}

func cookieSessionSubject(cookieHdr string) string {
	parts := strings.Split(cookieHdr, ";")
	var sessionID, firstPair string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if firstPair == "" {
			firstPair = p
		}
		key, val, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		if val == "" {
			continue
		}
		if key == "sessionid" || key == "session" || key == "jsessionid" {
			sessionID = val
			break
		}
	}
	if sessionID != "" {
		return "cookie:" + sessionID
	}
	if firstPair != "" {
		return "cookie:" + firstPair
	}
	return ""
}

// LoginCaptureLabel picks a stable display label from the login tool name.
func LoginCaptureLabel(toolName, fallback string) string {
	name := strings.ToLower(strings.TrimSpace(toolName))
	switch {
	case strings.Contains(name, "anxuadmin"), strings.Contains(name, "admin_login"), strings.HasPrefix(name, "admin"):
		return "admin-session"
	case strings.Contains(name, "mobile"):
		return "mobile-session"
	case strings.TrimSpace(fallback) != "":
		return fallback
	default:
		return toolName
	}
}
