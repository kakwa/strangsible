// Connection failures are reported separately from playbook failures so the
// queue can pause runs instead of retrying an unreachable host.
package ansible_playbook_wrapper

import (
	"errors"
	"strings"
)

// ErrSSHConnection marks a run that failed while dialing or authenticating an
// SSH connection. It is wrapped, not substituted, so the original error remains.
var ErrSSHConnection = errors.New("ssh connection failure")

// sshFailureMarkers are the strings Ansible emits for connection-level
// failures; command failures on a working connection do not match them.
var sshFailureMarkers = []string{
	"ssh dial ",
	"ssh handshake failed",
	"ssh: ",
	"host key ",
	"connection refused",
	"connection timed out",
	"i/o timeout",
	"no route to host",
	"unable to authenticate",
}

// isSSHConnectionFailure reports whether a failed run was caused by an SSH
// connection problem rather than by a task that ran on the remote host.
func isSSHConnectionFailure(result Result) bool {
	if result.ExitCode == 0 {
		return false
	}
	for _, task := range result.Tasks {
		if hasSSHFailureMarker(task.Error) {
			return true
		}
	}
	for _, entry := range result.Errors {
		if hasSSHFailureMarker(entry.Message) {
			return true
		}
	}
	return false
}

func hasSSHFailureMarker(message string) bool {
	message = strings.ToLower(message)
	for _, marker := range sshFailureMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
