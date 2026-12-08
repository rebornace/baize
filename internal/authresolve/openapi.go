package authresolve

import (
	"context"
	"strings"
	"time"

	"github.com/rebornace/baize/internal/identity"
)

type OpenAPISecurityResolver struct{}

func (OpenAPISecurityResolver) Resolve(_ context.Context, in ResolveInput) Result {
	if cands := CandidateIdentities(in); len(cands) > 0 {
		return resultFromIdentity(cands[0])
	}

	if len(in.DefaultHeaders) > 0 {
		return Result{
			Headers: cloneHeaders(in.DefaultHeaders),
			OK:      true,
		}
	}
	return Result{}
}

// CandidateIdentities returns identities to try for a tool call, preferred
// first. Callers should invoke with the first, and on auth failure walk the
// rest (same conversation may hold both a weak and a privileged login).
func CandidateIdentities(in ResolveInput) []identity.Identity {
	if in.ForceIdentityID != "" {
		if id, ok := findByID(in.Identities, in.ForceIdentityID); ok && !isExpired(id) {
			return []identity.Identity{id}
		}
	}

	preferCookie := prefersSessionCookie(in.ToolPath)
	var pool []identity.Identity
	if len(in.SecuritySchemes) > 0 {
		pool = filterScheme(in.Identities, in.SecuritySchemes)
		if len(pool) == 0 {
			pool = filterActive(in.Identities)
		}
	} else {
		pool = filterActive(in.Identities)
	}
	if len(pool) == 0 {
		return nil
	}

	primary := preferCredentialClass(pool, preferCookie)
	primarySet := map[string]bool{}
	for _, id := range primary {
		primarySet[id.ID] = true
	}
	var secondary []identity.Identity
	for _, id := range pool {
		if !primarySet[id.ID] {
			secondary = append(secondary, id)
		}
	}
	out := append(orderCandidates(primary), orderCandidates(secondary)...)
	return out
}

func prefersSessionCookie(toolPath string) bool {
	p := strings.ToLower(strings.TrimSpace(toolPath))
	if p == "" {
		return false
	}
	return strings.Contains(p, "/anxuadmin") ||
		strings.Contains(p, "/admin/") ||
		strings.HasSuffix(p, "/admin")
}

func findByID(ids []identity.Identity, id string) (identity.Identity, bool) {
	for _, item := range ids {
		if item.ID == id {
			return item, true
		}
	}
	return identity.Identity{}, false
}

func filterScheme(ids []identity.Identity, schemes []string) []identity.Identity {
	var out []identity.Identity
	for _, id := range ids {
		if isExpired(id) {
			continue
		}
		if schemeMatches(id.Scheme, schemes) {
			out = append(out, id)
		}
	}
	return out
}

func filterActive(ids []identity.Identity) []identity.Identity {
	var out []identity.Identity
	for _, id := range ids {
		if !isExpired(id) {
			out = append(out, id)
		}
	}
	return out
}

func schemeMatches(scheme string, schemes []string) bool {
	scheme = strings.TrimSpace(scheme)
	if scheme == "" {
		return false
	}
	for _, s := range schemes {
		if strings.EqualFold(strings.TrimSpace(s), scheme) {
			return true
		}
	}
	return false
}

func isExpired(id identity.Identity) bool {
	if id.ClaimsSummary == nil {
		return false
	}
	exp, ok := numericClaim(id.ClaimsSummary["exp"])
	if !ok {
		return false
	}
	return exp < float64(time.Now().Unix())
}

func numericClaim(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case uint:
		return float64(n), true
	default:
		return 0, false
	}
}

func pickFromCandidates(ids []identity.Identity, preferCookie bool) (identity.Identity, bool) {
	ordered := orderCandidates(preferCredentialClass(ids, preferCookie))
	if len(ordered) == 0 {
		return identity.Identity{}, false
	}
	return ordered[0], true
}

// orderCandidates prefers recently successful (LastUsed) identities, then the
// workspace default, then remaining non-env rows. This lets a privileged login
// used on a prior admin call win the next admin call even if a weaker account
// is still marked default.
func orderCandidates(ids []identity.Identity) []identity.Identity {
	if len(ids) <= 1 {
		return append([]identity.Identity(nil), ids...)
	}
	out := append([]identity.Identity(nil), ids...)
	// Stable-ish sort: higher rank first.
	for i := 0; i < len(out); i++ {
		best := i
		for j := i + 1; j < len(out); j++ {
			if candidateRank(out[j], out[best]) > 0 {
				best = j
			}
		}
		if best != i {
			out[i], out[best] = out[best], out[i]
		}
	}
	return out
}

func candidateRank(a, b identity.Identity) int {
	// Positive => a is better than b.
	aUsed, bUsed := !a.LastUsedAt.IsZero(), !b.LastUsedAt.IsZero()
	switch {
	case aUsed && bUsed:
		if a.LastUsedAt.After(b.LastUsedAt) {
			return 1
		}
		if b.LastUsedAt.After(a.LastUsedAt) {
			return -1
		}
	case aUsed && !bUsed:
		return 1
	case !aUsed && bUsed:
		return -1
	}
	if a.IsDefault != b.IsDefault {
		if a.IsDefault {
			return 1
		}
		return -1
	}
	if (a.Source != identity.SourceEnv) != (b.Source != identity.SourceEnv) {
		if a.Source != identity.SourceEnv {
			return 1
		}
		return -1
	}
	return 0
}

func preferCredentialClass(ids []identity.Identity, preferCookie bool) []identity.Identity {
	if len(ids) <= 1 {
		return ids
	}
	var matched []identity.Identity
	for _, id := range ids {
		_, hasCookie := id.CredentialHeaders["Cookie"]
		_, hasAuth := id.CredentialHeaders["Authorization"]
		if preferCookie {
			if hasCookie {
				matched = append(matched, id)
			}
			continue
		}
		if hasAuth {
			matched = append(matched, id)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return ids
}

func resultFromIdentity(id identity.Identity) Result {
	return Result{
		Headers:    cloneHeaders(id.CredentialHeaders),
		IdentityID: id.ID,
		OK:         len(id.CredentialHeaders) > 0,
	}
}

func cloneHeaders(h map[string]string) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = v
	}
	return out
}
