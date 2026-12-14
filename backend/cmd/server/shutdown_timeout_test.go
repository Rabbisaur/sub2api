package main

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestShutdownTimeout(t *testing.T) {
	for _, tt := range []struct {
		name    string
		seconds int
		want    time.Duration
	}{
		{name: "zero config", want: 30 * time.Second},
		{name: "negative value", seconds: -1, want: 30 * time.Second},
		{name: "configured value", seconds: 42, want: 42 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Server: config.ServerConfig{ShutdownTimeout: tt.seconds}}
			require.Equal(t, tt.want, shutdownTimeout(cfg))
		})
	}
}
