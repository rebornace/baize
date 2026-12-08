package openapi

import (
	"strings"

	"github.com/rebornace/baize/internal/hostedlogin"
	"github.com/rebornace/baize/internal/store"
)

// ApplyHostedLoginFormBodies forces password_form hosted-login tools to use
// application/x-www-form-urlencoded bodies and merges recipe fields into the
// tool InputSchema.
//
// Many Django/admin OpenAPI exports omit requestBody for HTML login POSTs.
// Without this overlay, invoke defaults to JSON and upstream returns 400 while
// a browser form login would succeed.
func ApplyHostedLoginFormBodies(routes []ToolRoute, hosted store.HostedLoginConfig) []ToolRoute {
	if len(routes) == 0 || !hosted.Enabled || len(hosted.Methods) == 0 {
		return routes
	}
	byTool := map[string]store.HostedLoginMethod{}
	for _, m := range hosted.Methods {
		if strings.TrimSpace(m.Mode) != hostedlogin.ModePasswordForm {
			continue
		}
		toolName := strings.TrimSpace(m.LoginTool)
		if toolName == "" || len(m.Fields) == 0 {
			continue
		}
		byTool[toolName] = m
	}
	if len(byTool) == 0 {
		return routes
	}

	out := append([]ToolRoute(nil), routes...)
	for i := range out {
		m, ok := byTool[out[i].Name]
		if !ok {
			continue
		}
		out[i].BodyKind = "form"
		out[i].InputSchema = mergeHostedFormSchema(out[i].InputSchema, m.Fields)
	}
	return out
}

func mergeHostedFormSchema(schema map[string]any, fields []store.HostedLoginField) map[string]any {
	out := map[string]any{"type": "object"}
	props := map[string]any{}
	if schema != nil {
		for k, v := range schema {
			out[k] = v
		}
		if existing, ok := schema["properties"].(map[string]any); ok {
			for k, v := range existing {
				props[k] = v
			}
		}
	}
	var required []any
	if raw, ok := out["required"].([]any); ok {
		required = append(required, raw...)
	}
	reqSet := map[string]bool{}
	for _, r := range required {
		if s, ok := r.(string); ok {
			reqSet[s] = true
		}
	}
	for _, f := range fields {
		arg := strings.TrimSpace(f.Arg)
		if arg == "" {
			arg = strings.TrimSpace(f.Name)
		}
		if arg == "" {
			continue
		}
		if _, exists := props[arg]; !exists {
			prop := map[string]any{"type": "string"}
			if label := strings.TrimSpace(f.Label); label != "" {
				prop["description"] = label
			}
			if strings.EqualFold(strings.TrimSpace(f.Input), "password") {
				prop["format"] = "password"
			}
			props[arg] = prop
		}
		if !reqSet[arg] {
			required = append(required, arg)
			reqSet[arg] = true
		}
	}
	out["properties"] = props
	if len(required) > 0 {
		out["required"] = required
	}
	out["type"] = "object"
	return out
}
