package service

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAttributionStateTable(t *testing.T) {
	b := config.AttributionBinding{Machine: "host", Callers: map[string]bool{"cli": true}}
	for _, tc := range []struct {
		header                          []string
		fallback                        string
		bound                           bool
		state, machine, caller, session string
	}{
		{nil, "", false, "unlabelled", "missing", "missing", "missing"},
		{nil, "", true, "partial", "key_bound", "missing", "missing"},
		{[]string{"v=1; bad=x"}, "sess", true, "invalid", "key_bound", "missing", "missing"},
		{[]string{"v=1;machine=other;project=p;caller=no;session=s"}, "", true, "complete", "conflict", "conflict", "asserted"},
		{[]string{"v=1;machine=HOST;caller=cli"}, "sess", true, "partial", "key_bound", "allowlisted", "client_header"},
		{[]string{"v=1;machine=desk-2;caller=task-1"}, "abc/Sk-123", false, "partial", "asserted", "asserted", "missing"},
	} {
		var binding config.AttributionBinding
		if tc.bound {
			binding = b
		}
		a := ResolveAttribution(tc.header, binding, "secret", tc.fallback)
		require.Equal(t, tc.state, a.State)
		require.Equal(t, tc.machine, a.Trust.Machine)
		require.Equal(t, tc.caller, a.Trust.Caller)
		require.Equal(t, tc.session, a.Trust.Session)
		if a.Trust.Machine == "conflict" {
			require.Equal(t, "other", a.ClaimedMachine)
			require.Equal(t, "host", a.Machine)
		}
	}
	require.Equal(t, "missing", ResolveAttribution(nil, b, "ost", "").Trust.Machine)
}

func TestAttributionBadHeader(t *testing.T) {
	limit := "v=1" + strings.Repeat(" ", 1021)
	require.Equal(t, "unlabelled", ResolveAttribution([]string{limit}, config.AttributionBinding{}, "", "").State)
	for _, tc := range []struct {
		headers []string
		reason  string
	}{
		{[]string{"v=1", "v=1"}, "multiple_headers"},
		{[]string{limit + " "}, "header_too_long"},
		{[]string{"machine=x"}, "invalid_version"},
		{[]string{"v=2"}, "invalid_version"},
		{[]string{"v=1;machine="}, "invalid_value"},
		{[]string{"v=1;x"}, "invalid_pair"},
		{[]string{"v=1;session=a;session=b"}, "invalid_pair"},
		{[]string{"v=1;project=" + strings.Repeat("a", 129)}, "invalid_value"},
		{[]string{"v=1;caller=a\rb"}, "invalid_value"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			a := ResolveAttribution(tc.headers, config.AttributionBinding{}, "", "")
			require.Equal(t, "invalid", a.State)
			require.Equal(t, tc.reason, a.Reason)
		})
	}
	for _, v := range []string{"foo/Sk-123", "aGHP_x", "xGHo_x", "xGhS_x", "aGITHUB_PAT_x", "aXOxB-x", "aXoxP-x", "fooeyJ", "fooAIza", "fooAKIA", "my-secret-key"} {
		require.Equal(t, "invalid", ResolveAttribution([]string{"v=1;project=" + v}, config.AttributionBinding{}, "secret", "").State)
	}
}

func TestAttributionDoesNotKeepInvalidClaims(t *testing.T) {
	bound := config.AttributionBinding{Machine: "station", Callers: map[string]bool{"cli": true}}
	a := ResolveAttribution([]string{"v=1;project=p;caller=cli;session=my-key"}, bound, "my-key", "fallback")
	require.Equal(t, "invalid", a.State)
	require.Equal(t, "invalid_value", a.Reason)
	require.Equal(t, "station", a.Machine)
	require.Empty(t, a.Project)
	require.Empty(t, a.Caller)
	require.Empty(t, a.Session)
	require.Equal(t, &AttributionTrust{"key_bound", "missing", "missing", "missing"}, a.Trust)
	a = ResolveAttribution([]string{"v=1;project=p"}, bound, "tat", "session-tat")
	require.Empty(t, a.Machine)
	require.Empty(t, a.Session)
	require.Equal(t, &AttributionTrust{"missing", "asserted", "missing", "missing"}, a.Trust)
}
