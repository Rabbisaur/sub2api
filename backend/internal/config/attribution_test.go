package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttributionKeyBindings(t *testing.T) {
	b, err := ParseAttributionBindings("5=NIN998:gpt-build|gpt-bypass,7=SUPERMICRO")
	require.NoError(t, err)
	require.True(t, b[5].Callers["gpt-build"])
	require.Equal(t, "SUPERMICRO", b[7].Machine)
	for _, s := range []string{"1=a,1=b", "1=a:x|x", "1=a:", "1=a|", "2=a,", "0=a", "foo=a", "1=ghp_x", "1=a:x/abc", "1=a:ok|"} {
		_, err := ParseAttributionBindings(s)
		require.Error(t, err)
	}
}

func TestAttributionSecretKeyBody(t *testing.T) {
	body := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		key, value string
		secret     bool
	}{
		{"hq-" + body, body, true},
		{"hq-" + body, "run-" + body, true},
		{"SK-MyCustomKey12345", "MyCustomKey12345", true},
		{"prefix-" + body, "run:" + body[4:19], false},
		{"prefix-" + body, "run:" + body[4:20], true},
		{"prefix-" + body, "run:456789ABCDEF0123", false},
		{"sk-test", "run-41-test", false},
		{"sk-1234567", "run-1234567", false},
		{"sk-12345678", "run-12345678", true},
		{"sk-123456789abcd", "123456789abcd", true},
	} {
		assert.Equal(t, tc.secret, AttributionSecret(tc.value, tc.key))
	}
	require.False(t, AttributionSecret("safe", "sk-"))
}
