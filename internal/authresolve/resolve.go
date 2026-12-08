package authresolve

import (
	"context"

	"github.com/rebornace/baize/internal/identity"
)

type Resolver interface {
	Resolve(ctx context.Context, in ResolveInput) Result
}

type ResolveInput struct {
	Identities      []identity.Identity
	SecuritySchemes []string
	DefaultHeaders  map[string]string
	ForceIdentityID string
	// ToolPath is the OpenAPI/HTTP path for the tool about to run (e.g. /anxuadmin/...).
	// When it looks like an admin/session path, cookie identities are preferred over
	// bearer tokens so a later mobile login does not steal admin API calls.
	ToolPath string
}

type Result struct {
	Headers    map[string]string
	IdentityID string
	OK         bool
}
