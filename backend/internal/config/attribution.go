package config

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var attributionSecret = regexp.MustCompile(`(?i:(^|[^a-z0-9])sk-|ghp_|gho_|ghs_|github_pat_|xoxb-|xoxp-)|eyJ|AIza|AKIA`)
var bindingName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// AttributionSecret is shared by operator bindings, ingress and export.
func AttributionSecret(s, key string) bool {
	if key != "" && strings.Contains(s, key) {
		return true
	}
	if body, ok := strings.CutPrefix(key, "sk-"); ok && len(body) >= 8 && strings.Contains(s, body) {
		return true
	}
	// Labels are ASCII. Check their windows without assuming a key prefix.
	const run = 16
	if len(key) >= run {
		for i := 0; i+run <= len(s); i++ {
			if strings.Contains(key, s[i:i+run]) {
				return true
			}
		}
	}
	return attributionSecret.MatchString(s)
}

type AttributionBinding struct {
	Machine string
	Callers map[string]bool
}

func ParseAttributionBindings(s string) (map[int64]AttributionBinding, error) {
	out := make(map[int64]AttributionBinding)
	if s == "" {
		return out, nil
	}
	bad := errors.New("gateway.attribution_key_bindings: expected unique positive IDs and safe machine[:caller|caller] names")
	valid := func(name string) bool { return bindingName.MatchString(name) && !AttributionSecret(name, "") }
	for _, entry := range strings.Split(s, ",") {
		idstr, names, ok := strings.Cut(entry, "=")
		id, err := strconv.ParseInt(idstr, 10, 64)
		if !ok || err != nil || id <= 0 || strings.HasPrefix(idstr, "+") {
			return nil, bad
		}
		if _, dup := out[id]; dup {
			return nil, bad
		}
		machine, list, hasList := strings.Cut(names, ":")
		if !valid(machine) {
			return nil, bad
		}
		b := AttributionBinding{Machine: machine}
		if hasList {
			b.Callers = make(map[string]bool)
			for _, name := range strings.Split(list, "|") {
				if !valid(name) || b.Callers[name] {
					return nil, bad
				}
				b.Callers[name] = true
			}
		}
		out[id] = b
	}
	return out, nil
}
