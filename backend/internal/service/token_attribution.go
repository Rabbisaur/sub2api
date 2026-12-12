package service

import (
	"context"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

type AttributionTrust struct {
	Machine string `json:"machine"`
	Project string `json:"project"`
	Session string `json:"session"`
	Caller  string `json:"caller"`
}
type TokenAttribution struct {
	V              int               `json:"v,omitempty"`
	State          string            `json:"state"`
	Machine        string            `json:"machine,omitempty"`
	Project        string            `json:"project,omitempty"`
	Session        string            `json:"session,omitempty"`
	Caller         string            `json:"caller,omitempty"`
	Trust          *AttributionTrust `json:"trust,omitempty"`
	ClaimedMachine string            `json:"claimed_machine,omitempty"`
	Reason         string            `json:"reason,omitempty"`
}

type attributionContextKey struct{}

func WithTokenAttribution(ctx context.Context, a *TokenAttribution) context.Context {
	if a == nil {
		return ctx
	}
	return context.WithValue(ctx, attributionContextKey{}, a)
}
func TokenAttributionFromContext(ctx context.Context) *TokenAttribution {
	if ctx == nil {
		return nil
	}
	a, _ := ctx.Value(attributionContextKey{}).(*TokenAttribution)
	return a
}
func UnavailableAttribution(reason string) *TokenAttribution {
	return &TokenAttribution{V: 1, State: "unavailable", Reason: reason}
}

var attributionValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func validAttributionValue(s, key string) bool {
	return attributionValue.MatchString(s) && !config.AttributionSecret(s, key)
}

func parseAttributionHeader(headers []string, key string) (map[string]string, string) {
	if len(headers) == 0 {
		return nil, ""
	}
	if len(headers) != 1 {
		return nil, "multiple_headers"
	}
	if len(headers[0]) > 1024 {
		return nil, "header_too_long"
	}
	claims := map[string]string{}
	for _, p := range strings.Split(headers[0], ";") {
		k, v, ok := strings.Cut(strings.Trim(p, " "), "=")
		switch k {
		case "v", "machine", "project", "session", "caller":
		default:
			return nil, "invalid_pair"
		}
		if !ok || claims[k] != "" {
			return nil, "invalid_pair"
		}
		if k != "v" && !validAttributionValue(v, key) {
			return nil, "invalid_value"
		}
		if k == "v" && v != "1" {
			return nil, "invalid_version"
		}
		claims[k] = v
	}
	if claims["v"] != "1" {
		return nil, "invalid_version"
	}
	return claims, ""
}

func ResolveAttribution(headers []string, b config.AttributionBinding, key, fallback string) *TokenAttribution {
	c, reason := parseAttributionHeader(headers, key)
	trust := &AttributionTrust{"missing", "missing", "missing", "missing"}
	a := &TokenAttribution{V: 1, Trust: trust, Machine: c["machine"], Project: c["project"], Caller: c["caller"], Session: c["session"], Reason: reason}
	if b.Machine != "" {
		if config.AttributionSecret(b.Machine, key) {
			a.Machine = ""
		} else {
			trust.Machine = "key_bound"
			if a.Machine != "" && !strings.EqualFold(b.Machine, a.Machine) {
				trust.Machine = "conflict"
				a.ClaimedMachine = a.Machine
			}
			a.Machine = b.Machine
		}
	} else if a.Machine != "" {
		trust.Machine = "asserted"
	}
	if a.Project != "" {
		trust.Project = "asserted"
	}
	if a.Caller != "" {
		switch {
		case len(b.Callers) == 0:
			trust.Caller = "asserted"
		case b.Callers[a.Caller]:
			trust.Caller = "allowlisted"
		default:
			trust.Caller = "conflict"
		}
	}
	if reason != "" {
		a.State = "invalid"
		return a
	}
	if a.Session != "" {
		trust.Session = "asserted"
	} else if validAttributionValue(fallback, key) {
		a.Session = fallback
		trust.Session = "client_header"
	}
	n := 0
	for _, v := range []string{a.Machine, a.Project, a.Caller, a.Session} {
		if v != "" {
			n++
		}
	}
	switch n {
	case 0:
		a.State = "unlabelled"
	case 4:
		a.State = "complete"
	default:
		a.State = "partial"
	}
	return a
}
