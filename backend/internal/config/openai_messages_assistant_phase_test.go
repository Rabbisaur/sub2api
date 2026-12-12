package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadOpenAIMessagesAssistantPhase(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		cfg, err := Load()
		require.NoError(t, err)
		require.False(t, cfg.Gateway.OpenAIMessagesAssistantPhaseEnabled)
	})

	t.Run("enabled by config file", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("gateway:\n  openai_messages_assistant_phase_enabled: true\n"), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
		cfg, err := Load()
		require.NoError(t, err)
		require.True(t, cfg.Gateway.OpenAIMessagesAssistantPhaseEnabled)
	})

	t.Run("environment overrides file", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("gateway:\n  openai_messages_assistant_phase_enabled: true\n"), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
		t.Setenv("GATEWAY_OPENAI_MESSAGES_ASSISTANT_PHASE_ENABLED", "false")
		cfg, err := Load()
		require.NoError(t, err)
		require.False(t, cfg.Gateway.OpenAIMessagesAssistantPhaseEnabled)
	})

	t.Run("enabled by environment", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("GATEWAY_OPENAI_MESSAGES_ASSISTANT_PHASE_ENABLED", "true")
		cfg, err := Load()
		require.NoError(t, err)
		require.True(t, cfg.Gateway.OpenAIMessagesAssistantPhaseEnabled)
	})
}
