package router

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSSHInstallerQuotesSecretsAndRejectsInjection(t *testing.T) {
	password := "a'$(touch /tmp/never-execute-ssh-test)`id`\\\"&:"
	script, e := sshInstallScript("https://n9e.example.com", "n9e-123", "agent", password)
	require.NoError(t, e)
	require.Contains(t, script, "[ ! -e /opt/categraf ] || exit 40")
	require.Contains(t, script, `hostname = "n9e-123"`)
	require.Contains(t, script, "FORCE=0\n")
	c := exec.Command("bash", "-n")
	c.Stdin = strings.NewReader(script)
	out, e := c.CombinedOutput()
	require.NoError(t, e, string(out))
	// Evaluate only the quoting expression, never the actual installation script.
	c = exec.Command("bash", "-c", "printf '%s' "+sshQuote(password))
	out, e = c.Output()
	require.NoError(t, e)
	require.Equal(t, password, string(out))
	for _, base := range []string{"https://host';id", "https://u:p@host", "ftp://host"} {
		_, e := sshInstallScript(base, "n9e-123", "", "")
		require.Error(t, e)
	}
	_, e = sshInstallScript("https://host", "n9e-';id", "", "")
	require.Error(t, e)
}
