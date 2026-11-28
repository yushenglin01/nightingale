package sshops

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

var configPath = regexp.MustCompile(`^/(etc|opt)/[a-zA-Z0-9_./-]{1,220}$`)

// Only discover config names and selected operational fields. Never return whole
// arbitrary files, environment variables, process arguments or credentials.
func configDiagnostic(action, path string) (string, error) {
	if !configPath.MatchString(path) || filepath.Clean(path) != path {
		return "", errors.New("ssh_ops_invalid_path")
	}
	if strings.HasPrefix(path, "/opt/") && !strings.Contains(path+"/", "/conf/") && !strings.Contains(path+"/", "/config/") {
		return "", errors.New("ssh_ops_invalid_path")
	}
	prefix := "p=$(readlink -f -- '" + path + "') || exit 2; case \"$p\" in /etc/*|/opt/*/conf|/opt/*/conf/*|/opt/*/config|/opt/*/config/*) ;; *) exit 2 ;; esac; "
	if action == "config_list" {
		return prefix + `[ -d "$p" ]; find "$p" -maxdepth 2 -type f \( -name '*.toml' -o -name '*.yaml' -o -name '*.yml' -o -name '*.conf' \) -print | sort | sed -n '1,200p'`, nil
	}
	switch filepath.Ext(path) {
	case ".toml", ".yaml", ".yml", ".conf":
	default:
		return "", errors.New("ssh_ops_invalid_path")
	}
	if action == "config_fingerprint" {
		return prefix + `[ -f "$p" ] || exit 2
case "$p" in *.toml|*.yaml|*.yml|*.conf) ;; *) exit 2 ;; esac
size=$(stat -c '%s' -- "$p") || exit 2
[ "$size" -le 1048576 ] || { echo 'configuration exceeds 1 MiB fingerprint limit'; exit 2; }
stat -c 'path=%n size=%s mode=%a owner=%U:%G modified=%y' -- "$p" || exit 2
sha256sum -- "$p"`, nil
	}
	return prefix + `[ -f "$p" ]; case "$p" in *.toml|*.yaml|*.yml|*.conf) ;; *) exit 2 ;; esac
echo 'Selected fields only; omitted/multiline fields are not proof of absence. No configuration is executed.'
awk 'NR > 4000 { exit } /^[[:space:]]*\[[a-zA-Z0-9_.-]+\][[:space:]]*$/ || /^[[:space:]]*\[\[[a-zA-Z0-9_.-]+\]\][[:space:]]*$/ || /^[[:space:]]*(address|host|port|server|servers|url|urls|endpoint|endpoints|controller|controller_name|enabled|disabled|interval|interval_times|timeout)[[:space:]]*[:=]/ {print NR ":" $0}' "$p"`, nil
}
