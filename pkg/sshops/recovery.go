package sshops

import "fmt"

// service is validated when the immutable proposal is created; since is the
// server's action start timestamp, never a caller-supplied shell fragment.
func recoveryCommand(service string, since int64) string {
	return fmt.Sprintf(`failed=0
echo 'recovery_window_start_unix=%d'
echo 'sample=1'; date -Is
systemctl --no-pager show --property=Id,LoadState,ActiveState,SubState,MainPID,NRestarts,Result,ActiveEnterTimestamp -- '%s' || failed=1
before=$(systemctl show --property=NRestarts --value -- '%s') || failed=1
systemctl is-active --quiet -- '%s' || failed=1
sleep 5
echo 'sample=2'; date -Is
systemctl --no-pager show --property=Id,LoadState,ActiveState,SubState,MainPID,NRestarts,Result,ActiveEnterTimestamp -- '%s' || failed=1
after=$(systemctl show --property=NRestarts --value -- '%s') || failed=1
systemctl is-active --quiet -- '%s' || failed=1
test "$before" = "$after" || failed=1
echo 'post_action_journal:'
journalctl --no-pager --output=short-iso --since '@%d' -n 120 -u '%s' || failed=1
echo 'Service stability only; evaluate logs and fresh business metrics separately.'
exit "$failed"`, since, service, service, service, service, service, service, since, service)
}
