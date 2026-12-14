package ansible_playbook_wrapper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAnsiblePlaybookWrapper(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AnsiblePlaybookWrapper Suite")
}

var _ = Describe("isSSHConnectionFailure", func() {
	for _, tt := range []struct {
		name   string
		result Result
		want   bool
	}{
		{
			name:   "successful run",
			result: Result{ExitCode: 0, Errors: []store.PlaybookLog{{Message: "ssh handshake failed"}}},
			want:   false,
		},
		{
			name: "pending host key",
			result: Result{
				ExitCode: 2,
				Errors: []store.PlaybookLog{{
					Event:   "error",
					Message: "fatal: [host]: UNREACHABLE! ssh: handshake failed: host key SHA256:abc is pending approval",
				}},
			},
			want: true,
		},
		{
			name: "unreachable task",
			result: Result{
				ExitCode: 2,
				Tasks: []TaskResult{{
					Task:   "Gather Facts",
					Host:   "host",
					Status: "unreachable",
					Error:  "ssh dial tcp 127.0.0.1:22: connect: connection refused",
				}},
			},
			want: true,
		},
		{
			name: "ordinary task failure",
			result: Result{
				ExitCode: 2,
				Tasks: []TaskResult{{
					Task:   "Install package",
					Host:   "host",
					Status: "failed",
					Error:  "package not found",
				}},
			},
			want: false,
		},
	} {
		It(tt.name, func() {
			Expect(isSSHConnectionFailure(tt.result)).To(Equal(tt.want))
		})
	}
})

var _ = Describe("runFailure", func() {
	It("returns nil for a successful run", func() {
		Expect(runFailure(Result{ExitCode: 0}, nil)).ToNot(HaveOccurred())
	})

	It("includes the display tail in a playbook failure", func() {
		err := runFailure(Result{
			ExitCode:    4,
			DisplayTail: "ERROR! the playbook could not be found",
		}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exited with code 4"))
		Expect(err.Error()).To(ContainSubstring("ERROR! the playbook could not be found"))
	})

	It("wraps an SSH connection failure and keeps the display tail", func() {
		err := runFailure(Result{
			ExitCode:    4,
			DisplayTail: "fatal: [host]: UNREACHABLE! ssh: handshake failed",
			Tasks: []TaskResult{{
				Task:   "Gather Facts",
				Host:   "host",
				Status: "unreachable",
				Error:  "ssh: handshake failed",
			}},
		}, nil)
		Expect(errors.Is(err, ErrSSHConnection)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("ssh: handshake failed"))
	})

	It("returns a transport error unchanged", func() {
		runErr := errors.New("worker connection lost")
		Expect(runFailure(Result{}, runErr)).To(Equal(runErr))
	})

	It("appends the display tail to a transport or setup error", func() {
		err := runFailure(Result{
			DisplayTail: "Traceback (most recent call last):\nRuntimeError: boom",
		}, errors.New("ansible: playbook run failed"))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ansible: playbook run failed"))
		Expect(err.Error()).To(ContainSubstring("RuntimeError: boom"))
	})
})

var _ = Describe("inventoryFailure", func() {
	It("flags a missing inventory path and includes the captured output", func() {
		pb := cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: GinkgoT().TempDir()}
		err := inventoryFailure(pb, Result{DisplayTail: "WARNING: no inventory"}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(filepath.Join(pb.WorkingDir, "hosts.yml")))
		Expect(err.Error()).To(ContainSubstring("does not exist"))
		Expect(err.Error()).To(ContainSubstring("WARNING: no inventory"))
	})

	It("accepts an existing inventory file or directory", func() {
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("localhost\n"), 0o600)).To(Succeed())
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())

		Expect(os.Mkdir(filepath.Join(dir, "inventory"), 0o755)).To(Succeed())
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "inventory", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
	})

	It("accepts an inline host list and an omitted inventory", func() {
		dir := GinkgoT().TempDir()
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "sun.kakwalab.ovh,", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
		Expect(inventoryFailure(cfg.PlaybookConfig{WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
	})

	It("keeps an existing failure and adds the missing inventory", func() {
		pb := cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: GinkgoT().TempDir()}
		base := errors.New("worker socket closed")
		err := inventoryFailure(pb, Result{}, base)
		Expect(errors.Is(err, base)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("does not exist"))
		Expect(err.Error()).To(ContainSubstring("worker socket closed"))
	})
})
