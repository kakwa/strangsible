package ansible_test

import (
	"github.com/kakwa/strangsible/controller/ansible"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunner(t *testing.T) {
	runner, err := ansible.NewRunner(nil, t.TempDir())
	if err != nil {
		t.Fatalf("ansible.NewRunner() error: %v", err)
	}
	defer runner.Close()

	dir := t.TempDir()
	okPlaybook := writePlaybook(t, dir, "ok.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
	failPlaybook := writePlaybook(t, dir, "fail.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Fail on purpose
      ansible.builtin.fail:
        msg: expected failure
`)

	t.Run("success", func(t *testing.T) {
		result, err := runner.Run("--diff", "-i", "localhost,", okPlaybook)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Errorf("ExitCode = %d, want 0", result.ExitCode)
		}
		if len(result.Hosts) != 1 || result.Hosts[0].Host != "localhost" || result.Hosts[0].Ok != 1 {
			t.Errorf("Hosts = %+v, want localhost with ok=1", result.Hosts)
		}
		if len(result.Tasks) != 1 || result.Tasks[0].Task != "Say hello" || result.Tasks[0].Status != "ok" {
			t.Errorf("Tasks = %+v, want one ok task named Say hello", result.Tasks)
		}
	})

	// Local connection avoids SSH for the embedded-interpreter tests below.
	local := []string{"-i", "localhost,", "-e", "ansible_connection=local"}

	t.Run("facts", func(t *testing.T) {
		playbook := writePlaybook(t, dir, "facts.yml", `
- hosts: all
  gather_facts: true
  tasks:
    - name: Use facts
      ansible.builtin.debug:
        msg: "hello {{ ansible_hostname }}"
`)
		args := append([]string{"--diff"}, append(local, playbook)...)
		result, err := runner.Run(args...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
		}
		facts, ok := result.Facts["localhost"]
		if !ok || !strings.Contains(string(facts), "ansible_hostname") {
			t.Fatalf("Facts = %v, want ansible_facts for localhost", result.Facts)
		}
	})

	t.Run("facts are not carried between runs", func(t *testing.T) {
		playbook := writePlaybook(t, dir, "no-facts.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		args := append([]string{"--diff"}, append(local, playbook)...)
		result, err := runner.Run(args...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if len(result.Facts) != 0 {
			t.Fatalf("Facts = %v, want no facts", result.Facts)
		}
	})

	t.Run("failure", func(t *testing.T) {
		result, err := runner.Run("--diff", "-i", "localhost,", failPlaybook)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if result.ExitCode != 2 {
			t.Errorf("ExitCode = %d, want 2", result.ExitCode)
		}
		if len(result.Hosts) != 1 || result.Hosts[0].Failed != 1 {
			t.Errorf("Hosts = %+v, want localhost with failed=1", result.Hosts)
		}
		if len(result.Tasks) != 1 || result.Tasks[0].Status != "failed" ||
			!strings.Contains(result.Tasks[0].Error, "expected failure") {
			t.Errorf("Tasks = %+v, want one failed task with the failure message", result.Tasks)
		}
	})

	t.Run("playbook errors", func(t *testing.T) {
		args := append([]string{"--diff"}, append(local, failPlaybook)...)
		result, err := runner.Run(args...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		var displayError bool
		for _, entry := range result.Errors {
			if strings.Contains(entry.Message, "expected failure") {
				displayError = true
			}
		}
		if !displayError {
			t.Errorf("Errors = %+v, want the play-level failure message", result.Errors)
		}
	})

	// These subtests verify that results are not degraded when playbooks run
	// repeatedly in the same process: the recorded diff must appear every
	// time (the CLI args are rebuilt per run) and repeated error messages
	// must not be swallowed by Ansible's process-wide display deduplication.
	t.Run("diff", func(t *testing.T) {
		dest := filepath.Join(dir, "diff.txt")
		playbook := writePlaybook(t, dir, "diff.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Write marker
      ansible.builtin.copy:
        content: "marker\n"
        dest: `+dest+`
`)
		_ = os.Remove(dest)
		result, err := runner.Run(append([]string{"--diff"}, append(local, playbook)...)...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if len(result.Tasks) != 1 || result.Tasks[0].Status != "changed" ||
			!strings.Contains(result.Tasks[0].Diff, "--- before") ||
			!strings.Contains(result.Tasks[0].Diff, "marker") {
			t.Errorf("Tasks = %+v, want one changed task with a rendered diff containing marker", result.Tasks)
		}
	})

	t.Run("repeated error", func(t *testing.T) {
		playbook := writePlaybook(t, dir, "repeat-fail.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Fail on purpose
      ansible.builtin.fail:
        msg: repeat-me failure
`)
		args := append([]string{"--diff"}, append(local, playbook)...)
		for i := 0; i < 2; i++ {
			result, err := runner.Run(args...)
			skipIfAnsibleMissing(t, err)
			if err != nil {
				t.Fatalf("Run() error: %v", err)
			}
			var displayError bool
			for _, entry := range result.Errors {
				if strings.Contains(entry.Message, "repeat-me failure") {
					displayError = true
				}
			}
			if !displayError {
				t.Fatalf("Run %d Errors = %+v, want the play-level failure message", i+1, result.Errors)
			}
			if len(result.Tasks) != 1 || !strings.Contains(result.Tasks[0].Error, "repeat-me failure") {
				t.Fatalf("Run %d Tasks = %+v, want the task error message", i+1, result.Tasks)
			}
		}
	})

	t.Run("streams tasks as they finish", func(t *testing.T) {
		// Task 1 finishes immediately, then Task 2 pauses briefly so we can prove
		// Task 1 was delivered to onTask BEFORE the playbook run returned.
		playbook := writePlaybook(t, dir, "stream.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: First task
      ansible.builtin.debug:
        msg: one
    - name: Wait briefly
      ansible.builtin.pause:
        seconds: 1
    - name: Last task
      ansible.builtin.debug:
        msg: two
`)
		var (
			firstAt      time.Time
			pauseStartAt time.Time
			started      []string
			got          []ansible.TaskResult
		)
		args := append([]string{"--diff"}, append(local, playbook)...)
		result, err := runner.RunStream(func(ev ansible.StreamEvent) {
			switch ev.Type {
			case "task_start":
				if ev.TaskStart != nil {
					started = append(started, ev.TaskStart.Task)
					if ev.TaskStart.Task == "Wait briefly" && pauseStartAt.IsZero() {
						pauseStartAt = time.Now()
					}
				}
			case "task":
				if ev.Task != nil {
					if ev.Task.Task == "First task" && firstAt.IsZero() {
						firstAt = time.Now()
					}
					got = append(got, *ev.Task)
				}
			}
		}, args...)
		doneAt := time.Now()
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("RunStream() error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
		}
		if len(started) != 3 || started[0] != "First task" || started[1] != "Wait briefly" || started[2] != "Last task" {
			t.Fatalf("started tasks = %+v, want [First task, Wait briefly, Last task]", started)
		}
		if pauseStartAt.IsZero() || doneAt.Sub(pauseStartAt) < 500*time.Millisecond {
			t.Fatalf("Wait briefly task_start was not streamed before pause completed (delta=%v)", doneAt.Sub(pauseStartAt))
		}
		if len(got) != 3 {
			t.Fatalf("streamed tasks = %+v, want 3", got)
		}
		if got[0].Task != "First task" || got[1].Task != "Wait briefly" || got[2].Task != "Last task" {
			t.Fatalf("unexpected task order: %+v", got)
		}
		if firstAt.IsZero() || doneAt.Sub(firstAt) < 500*time.Millisecond {
			t.Fatalf("First task was not streamed before playbook completed (delta=%v)", doneAt.Sub(firstAt))
		}
		if got[0].FinishedAt.IsZero() || got[2].FinishedAt.IsZero() {
			t.Fatalf("expected non-zero FinishedAt timestamps: %+v", got)
		}
		if !got[2].FinishedAt.After(got[0].FinishedAt) {
			t.Fatalf("expected Last task FinishedAt (%v) after First task (%v)", got[2].FinishedAt, got[0].FinishedAt)
		}
	})

	// Regression: Ansible's TaskQueueManager replaces the process-wide
	// SIGINT/SIGTERM handlers with its own during a run, which used to
	// clobber the C-level handler os/signal installs. After a playbook run
	// the signal must still be delivered to a Notify channel.
	t.Run("signal delivery", func(t *testing.T) {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		defer signal.Stop(ch)

		result, err := runner.Run(append([]string{"--diff"}, append(local, okPlaybook)...)...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
		}

		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case s := <-ch:
			if s != syscall.SIGTERM {
				t.Fatalf("received unexpected signal %v", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("SIGTERM was not delivered to the os/signal channel after a playbook run")
		}
	})

	t.Run("env variables are set for the run and restored afterwards", func(t *testing.T) {
		checkSet := writePlaybook(t, dir, "env-set.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Verify env var is set
      ansible.builtin.assert:
        that:
          - lookup('env', 'STRANGSIBLE_TEST_ENV') == 'from-config'
`)
		checkUnset := writePlaybook(t, dir, "env-unset.yml", `
- hosts: all
  gather_facts: false
  tasks:
    - name: Verify env var is restored
      ansible.builtin.assert:
        that:
          - lookup('env', 'STRANGSIBLE_TEST_ENV') == ''
`)
		argsSet := append([]string{"--diff"}, append(local, checkSet)...)
		result, err := runner.RunDirEnvStream(dir, map[string]string{"STRANGSIBLE_TEST_ENV": "from-config"}, nil, argsSet...)
		skipIfAnsibleMissing(t, err)
		if err != nil {
			t.Fatalf("RunDirEnvStream() error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0 (tail: %s)", result.ExitCode, result.DisplayTail)
		}

		argsUnset := append([]string{"--diff"}, append(local, checkUnset)...)
		result, err = runner.RunDirEnvStream(dir, nil, nil, argsUnset...)
		if err != nil {
			t.Fatalf("RunDirEnvStream() restore check error: %v", err)
		}
		if result.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0 (tail: %s)", result.ExitCode, result.DisplayTail)
		}
	})
}

func writePlaybook(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("write playbook: %v", err)
	}
	return path
}

func skipIfAnsibleMissing(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "No module named 'ansible'") {
		t.Skip("ansible is not installed in the embedded Python environment")
	}
}
