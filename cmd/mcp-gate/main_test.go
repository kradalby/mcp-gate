package main

import (
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStartupAddresses(t *testing.T) {
	for name, tc := range map[string]struct {
		local, hub string
		want       error
	}{
		"IPv4":           {"127.0.0.1:63484", "http://localhost", os.ErrNotExist},
		"IPv6":           {"[::1]:63484", "http://[::1]:65535", os.ErrNotExist},
		"first port":     {"127.0.0.1:63484", "http://localhost:1", os.ErrNotExist},
		"all interfaces": {":63484", "http://localhost", errLocalAddr},
		"all IPv4":       {"0.0.0.0:63484", "http://localhost", errLocalAddr},
		"all IPv6":       {"[::]:63484", "http://localhost", errLocalAddr},
		"non-loopback":   {"192.0.2.1:63484", "http://localhost", errLocalAddr},
		"no local port":  {"127.0.0.1", "http://localhost", errLocalAddr},
		"scheme":         {"127.0.0.1:63484", "https://demo:SECRET@localhost", errHubURL},
		"no host":        {"127.0.0.1:63484", "http://", errHubURL},
		"empty hostname": {"127.0.0.1:63484", "http://:8000", errHubURL},
		"zero port":      {"127.0.0.1:63484", "http://localhost:0", errHubURL},
		"port overflow":  {"127.0.0.1:63484", "http://localhost:65536", errHubURL},
	} {
		t.Run(name, func(t *testing.T) {
			// A missing key stops startup before the node can join, even if validation fails open.
			dir := t.TempDir()
			args := []string{"--state-dir=" + dir, "--auth-key-file=" + dir + "/missing", "--local-addr=" + tc.local, "--hub-url=" + tc.hub}
			err := newCommand(slog.Default()).ParseAndRun(t.Context(), args)
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "SECRET")
		})
	}
}
