package cfg

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

func TestCfg(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Cfg Suite")
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// testEncKey is a valid base64-encoded 32-byte AES key for tests.
const testEncKey = "RvqhTgfr7wvM1hvh3GEG8gUr8nBMdYCsxTndUXidwkw="

// writeTree writes server.yml, project.yml and the project's .strangsible.yml
// under a fresh temp dir and returns the server and project paths.
func writeTree(server, project, strangsible string) (string, string, error) {
	if !strings.Contains(server, "dsn:") {
		server = "database:\n  dsn: postgres://postgres@localhost/strangsible\n" + server
	}
	if !strings.Contains(server, "encryption:") {
		server = "encryption:\n  key: " + testEncKey + "\n" + server
	}
	dir := GinkgoT().TempDir()
	serverPath := filepath.Join(dir, "server.yml")
	projectPath := filepath.Join(dir, "project.yml")
	targetDir := filepath.Join(dir, "proj")
	if err := writeFile(serverPath, server); err != nil {
		return "", "", err
	}
	if err := writeFile(projectPath, strings.ReplaceAll(project, "__TARGET__", targetDir)); err != nil {
		return "", "", err
	}
	if strangsible != "" {
		// Absolute paths in fixtures must point inside the checkout, which
		// is only known here.
		strangsible = strings.ReplaceAll(strangsible, "__TARGET__", targetDir)
		if err := writeFile(filepath.Join(targetDir, ".strangsible.yml"), strangsible); err != nil {
			return "", "", err
		}
	}
	return serverPath, projectPath, nil
}

const (
	projectOne = `
projects:
  - name: one
    path: __TARGET__
`
	projectGit = `
projects:
  - name: one
    path: __TARGET__
    git:
      url: https://example.com/one.git
      branch: main
      token: abc
`
	strangsibleMinimal = `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`
	strangsibleFull = `
working_dir: playbooks
options:
  user: admin
  ssh:
    enabled: true
    use_agent: true
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      user: deploy
      become: true
      become_method: su
      become_user: root
      become_password_file: /run/secrets/become
      connection_password_file: /run/secrets/conn
      vault_password_file: /run/secrets/vault
      ssh:
        port: 2222
        host_key_policy: auto
  - name: dns
    playbook: dns.yml
    inventory: __TARGET__/abs-inventory
`
)

var _ = Describe("TestLoad", func() {
	It("loads a full server, project and project configuration", func() {
		serverPath, projectPath, err := writeTree(`
listen_addr: ":9000"
log_level: debug
river_logs:
  level: error
database_logs:
  level: debug
schedule: "@every 5m"
database:
  dsn: postgres://u:p@localhost/db
`, projectOne, strangsibleFull)
		Expect(err).NotTo(HaveOccurred())

		targetDir := filepath.Join(filepath.Dir(projectPath), "proj")
		wd := filepath.Join(targetDir, "playbooks")

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())

		got := cfg.Server
		Expect(got.ListenAddr).To(Equal(":9000"))
		Expect(got.LogLevel).To(Equal("debug"))
		Expect(got.RiverLogs.Level).To(Equal("error"))
		Expect(got.DatabaseLogs.Level).To(Equal("debug"))
		Expect(got.Schedule).To(Equal("@every 5m"))
		Expect(got.Database.DSN).To(Equal("postgres://u:p@localhost/db"))

		Expect(cfg.Projects).To(HaveLen(1))
		tr := cfg.Projects[0]
		Expect(tr.Name).To(Equal("one"))
		Expect(tr.Path).To(Equal(targetDir))
		Expect(tr.Git.IsSet()).To(BeFalse())
		Expect(tr.WorkingDir).To(Equal(wd))
		Expect(tr.Playbooks).To(HaveLen(2))

		site := tr.Playbooks[0]
		Expect(site.Name).To(Equal("site"))
		Expect(site.Playbook).To(Equal("site.yml"))
		Expect(site.Inventory).To(Equal("inventory"))
		Expect(site.WorkingDir).To(Equal(wd))
		Expect(site.ProjectName).To(Equal("one"))
		Expect(site.ProjectPath).To(Equal(targetDir))
		Expect(site.SSHKey()).To(Equal("one/site"))
		Expect(site.Options.User).To(Equal("deploy"))
		Expect(site.Options.Become).To(BeTrue())
		Expect(site.Options.BecomeMethod).To(Equal("su"))
		Expect(site.Options.BecomeUser).To(Equal("root"))
		Expect(site.Options.BecomePasswordFile).To(Equal("/run/secrets/become"))
		Expect(site.Options.ConnectionPasswordFile).To(Equal("/run/secrets/conn"))
		Expect(site.Options.VaultPasswordFile).To(Equal("/run/secrets/vault"))
		Expect(site.Options.SSH.UseAgent).To(BeTrue())
		Expect(site.Options.SSH.Port).To(Equal(2222))
		Expect(site.Options.SSH.HostKeyPolicy).To(Equal(PolicyAuto))
		Expect(site.Options.SSH.User).To(Equal("deploy"))
		// Host-key files only come from project.yml declarations; the
		// auto policy needs no path.
		Expect(site.Options.SSH.KnownHostsFile).To(BeEmpty())
		Expect(site.Options.SSH.CAFiles).To(BeEmpty())

		dns := tr.Playbooks[1]
		Expect(dns.Name).To(Equal("dns"))
		Expect(dns.Options.User).To(Equal("admin"))
		Expect(dns.Options.Become).To(BeFalse())
		Expect(dns.Options.SSH.Port).To(Equal(22))
		Expect(dns.Options.SSH.HostKeyPolicy).To(Equal(PolicyAPI))
		Expect(dns.Options.SSH.User).To(Equal("admin"))
		Expect(dns.SSHKey()).To(Equal("one/dns"))

		_, ok := tr.Playbook("site")
		Expect(ok).To(BeTrue())
		_, ok = tr.Playbook("missing")
		Expect(ok).To(BeFalse())

		Expect(site.PlaybookPath()).To(Equal(filepath.Join(wd, "site.yml")))
		Expect(site.InventoryPath()).To(Equal(filepath.Join(wd, "inventory")))
		Expect(dns.PlaybookPath()).To(Equal(filepath.Join(wd, "dns.yml")))
		Expect(dns.InventoryPath()).To(Equal(filepath.Join(targetDir, "abs-inventory")))

		wantArgs := []string{
			"--diff", "-i", "inventory",
			"--connection", "strangsible_ssh",
			"-u", "deploy",
			"-b", "--become-method", "su", "--become-user", "root", "--become-password-file", "/run/secrets/become",
			"--connection-password-file", "/run/secrets/conn",
			"--vault-password-file", "/run/secrets/vault",
			"site.yml",
		}
		Expect(site.Args()).To(Equal(wantArgs))
		Expect(dns.Args()).To(Equal([]string{"--diff", "-i", filepath.Join(targetDir, "abs-inventory"), "--connection", "strangsible_ssh", "-u", "admin", "dns.yml"}))

		wantCheck := append([]string{"--diff", "-i", "inventory", "--check"}, wantArgs[3:]...)
		Expect(site.Args(true)).To(Equal(wantCheck))

		// A host-scoped run adds --limit as a separate argv element.
		Expect(site.ArgsWithLimit(true, "web1")).To(Equal([]string{
			"--diff", "-i", "inventory", "--check", "--limit", "web1",
			"--connection", "strangsible_ssh",
			"-u", "deploy", "-b", "--become-method", "su", "--become-user", "root",
			"--become-password-file", "/run/secrets/become",
			"--connection-password-file", "/run/secrets/conn",
			"--vault-password-file", "/run/secrets/vault", "site.yml",
		}))
	})

	It("accepts warning as an alias for warn in river_logs.level", func() {
		serverPath, projectPath, err := writeTree("river_logs:\n  level: warning\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.RiverLogs.Level).To(Equal("warn"))
	})
})

var _ = Describe("TestLoadRetention", func() {
	It("applies server and per-project retention settings", func() {
		serverPath, projectPath, err := writeTree(`
retention:
  interval: 2h
  max_age: 48h
  max_count: 1000
`, `
projects:
  - name: one
    path: __TARGET__
    retention:
      max_count: 7
`, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Retention.Interval).To(Equal(2 * time.Hour))
		Expect(cfg.Server.Retention.MaxAge).To(Equal(48 * time.Hour))
		Expect(cfg.Server.Retention.MaxCount).To(Equal(1000))
		Expect(cfg.Projects).To(HaveLen(1))
		Expect(cfg.Projects[0].Retention.MaxCount).To(Equal(7))
		Expect(cfg.Projects[0].Retention.MaxAge).To(Equal(time.Duration(0)))
	})
})

var _ = Describe("TestLoadTLS", func() {
	It("loads the TLS certificate and key files", func() {
		serverPath, projectPath, err := writeTree(`
tls:
  enabled: true
  cert_file: /etc/strangsible/tls.crt
  key_file: /etc/strangsible/tls.key
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.TLS.Enabled).To(BeTrue())
		Expect(cfg.Server.TLS.CertFile).To(Equal("/etc/strangsible/tls.crt"))
		Expect(cfg.Server.TLS.KeyFile).To(Equal("/etc/strangsible/tls.key"))
	})

	It("keeps TLS disabled without the enabled flag, files or not", func() {
		serverPath, projectPath, err := writeTree(`
tls:
  cert_file: /etc/strangsible/tls.crt
  key_file: /etc/strangsible/tls.key
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.TLS.Enabled).To(BeFalse())
	})
})

var _ = Describe("TestLoadRejectsIncompleteTLS", func() {
	It("rejects tls.enabled without both files", func() {
		serverPath, projectPath, err := writeTree(`
tls:
  enabled: true
  cert_file: /etc/strangsible/tls.crt
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("tls.cert_file"))
	})
})

var _ = Describe("TestLoadEncryption", func() {
	It("loads a valid key", func() {
		serverPath, _, err := writeTree("encryption:\n  key: "+testEncKey+"\n", "projects: []\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := LoadServer(serverPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Encryption.Key).To(Equal(testEncKey))
	})

	It("rejects a missing key", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "server.yml")
		Expect(writeFile(path, "database:\n  dsn: postgres://postgres@localhost/strangsible\n")).To(Succeed())
		_, err := LoadServer(path)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("encryption.key is required"))
	})

	It("rejects a key that is not base64", func() {
		serverPath, _, err := writeTree("encryption:\n  key: '!!!'\n", "projects: []\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		_, err = LoadServer(serverPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not valid base64"))
	})

	It("rejects a key of the wrong length", func() {
		// base64 of ten zero bytes: decodes to 10 bytes, not 16/24/32.
		serverPath, _, err := writeTree("encryption:\n  key: AAAAAAAAAAAAAA==\n", "projects: []\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		_, err = LoadServer(serverPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("16, 24 or 32 bytes"))
	})
})

var _ = Describe("TestLoadHostCleanup", func() {
	It("applies server and per-project host cleanup settings", func() {
		serverPath, projectPath, err := writeTree(`
host_cleanup:
  interval: 3h
  delay: 168h
`, `
projects:
  - name: one
    path: __TARGET__
    host_cleanup:
      delay: 24h
`, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.HostCleanup.Interval).To(Equal(3 * time.Hour))
		Expect(cfg.Server.HostCleanup.Delay).To(Equal(168 * time.Hour))
		Expect(cfg.Projects).To(HaveLen(1))
		Expect(cfg.Projects[0].HostCleanup.Delay).To(Equal(24 * time.Hour))
	})
})

var _ = Describe("TestLoadHostCleanupSentinel", func() {
	It("treats a negative delay as the never-clean sentinel", func() {
		serverPath, projectPath, err := writeTree(`
host_cleanup:
  delay: -1h
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.HostCleanup.Delay).To(BeNumerically("<", 0))
		Expect(cfg.Server.HostCleanup.Interval).To(Equal(time.Hour))
		Expect(cfg.Server.HostCleanup.Enabled()).To(BeFalse())
	})

	It("defaults the delay and interval when the block is set", func() {
		serverPath, projectPath, err := writeTree(`
host_cleanup:
  interval: 3h
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.HostCleanup.Delay).To(Equal(30 * 24 * time.Hour))
		Expect(cfg.Server.HostCleanup.Interval).To(Equal(3 * time.Hour))
		Expect(cfg.Server.HostCleanup.Enabled()).To(BeTrue())
	})
})

var _ = Describe("TestLoadRetentionSentinel", func() {
	It("treats negative limits as the never-clean sentinel", func() {
		serverPath, projectPath, err := writeTree(`
retention:
  max_age: -1h
  max_count: -1
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Retention.MaxAge).To(BeNumerically("<", 0))
		Expect(cfg.Server.Retention.MaxCount).To(Equal(-1))
		Expect(cfg.Server.Retention.Interval).To(Equal(time.Hour))
		Expect(cfg.Server.Retention.Enabled()).To(BeFalse())
	})

	It("defaults unset limits when the block is set", func() {
		serverPath, projectPath, err := writeTree(`
retention:
  max_count: 5
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Retention.MaxAge).To(Equal(180 * 24 * time.Hour))
		Expect(cfg.Server.Retention.MaxCount).To(Equal(5))
		Expect(cfg.Server.Retention.Interval).To(Equal(time.Hour))
		Expect(cfg.Server.Retention.Enabled()).To(BeTrue())
	})
})

var _ = Describe("TestLoadDefaults", func() {
	It("fills in the default server, project and playbook values", func() {
		serverPath, projectPath, err := writeTree("# empty\n", projectOne, `
playbooks:
  - name: site
    playbook: __TARGET__/site.yml
    inventory: __TARGET__/inventory
`)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.ListenAddr).To(Equal(":8080"))
		Expect(cfg.Server.LogLevel).To(Equal("info"))
		Expect(cfg.Server.RiverLogs.Level).To(Equal("warn"))
		Expect(cfg.Server.DatabaseLogs.Level).To(Equal("warn"))
		Expect(cfg.Server.Schedule).To(Equal("@every 15m"))
		Expect(cfg.Server.ScheduleJitter).NotTo(BeNil())
		Expect(*cfg.Server.ScheduleJitter).To(Equal(5 * time.Minute))
		Expect(cfg.Server.ProblemDocsURL).To(Equal("https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md"))
		// Retention and host cleanup stay off when their blocks are absent.
		Expect(cfg.Server.Retention).To(Equal(RetentionConfig{}))
		Expect(cfg.Server.HostCleanup).To(Equal(HostCleanupConfig{}))
		targetDir := filepath.Join(filepath.Dir(projectPath), "proj")
		Expect(cfg.Projects[0].WorkingDir).To(Equal(targetDir))
		pb := cfg.Projects[0].Playbooks[0]
		Expect(pb.Schedule).To(BeEmpty())
		// Every playbook resolves to a complete SSH configuration: the
		// strangsible_ssh connection is always used, so even a playbook without
		// an ssh block gets defaults (user fallback, port, policy).
		Expect(pb.Options.Connection).To(Equal("strangsible_ssh"))
		Expect(pb.Options.SSH.User).To(BeEmpty())
		Expect(pb.Options.SSH.Port).To(Equal(22))
		Expect(pb.Options.SSH.HostKeyPolicy).To(Equal(PolicyAPI))
		Expect(pb.Options.SSH.KnownHostsFile).To(BeEmpty())
		Expect(pb.Options.Become).To(BeFalse())
		Expect(pb.Options.User).To(BeEmpty())
		absPlaybook := filepath.Join(filepath.Dir(projectPath), "proj", "site.yml")
		absInventory := filepath.Join(filepath.Dir(projectPath), "proj", "inventory")
		Expect(pb.PlaybookPath()).To(Equal(absPlaybook))
		Expect(pb.InventoryPath()).To(Equal(absInventory))
		Expect(pb.Args()).To(Equal([]string{"--diff", "-i", absInventory, "--connection", "strangsible_ssh", absPlaybook}))
	})

	It("keeps an explicitly configured problem_docs_url", func() {
		serverPath, projectPath, err := writeTree("problem_docs_url: https://example.com/problems.md\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.ProblemDocsURL).To(Equal("https://example.com/problems.md"))
	})

	It("rejects a problem_docs_url that is not an http(s) URL", func() {
		serverPath, projectPath, err := writeTree("problem_docs_url: not-a-url\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("problem_docs_url"))
	})

	It("keeps an explicitly configured webhook_url and trims trailing slashes", func() {
		serverPath, projectPath, err := writeTree("webhook_url: https://strangsible.example.com/\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.WebhookURL).To(Equal("https://strangsible.example.com"))
	})

	It("rejects a webhook_url that is not an http(s) URL", func() {
		serverPath, projectPath, err := writeTree("webhook_url: not-a-url\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("webhook_url"))
	})
})

var _ = Describe("TestLoadSandbox", func() {
	It("enables sandboxing when the block is absent", func() {
		serverPath, projectPath, err := writeTree("# empty\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Sandbox.IsEnabled()).To(BeTrue())
	})

	It("keeps sandboxing on with an explicit enabled: true", func() {
		serverPath, projectPath, err := writeTree("sandbox:\n  enabled: true\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Sandbox.IsEnabled()).To(BeTrue())
	})

	It("honours an explicit enabled: false", func() {
		serverPath, projectPath, err := writeTree("sandbox:\n  enabled: false\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Sandbox.IsEnabled()).To(BeFalse())
	})

	It("loads the allow lists", func() {
		serverPath, projectPath, err := writeTree(`
sandbox:
  read_allow:
    - /etc/machine-id
  write_allow:
    - /var/cache/strangsible
  exec_allow:
    - /usr/local/bin/foo
`, projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Server.Sandbox.ReadAllow).To(Equal([]string{"/etc/machine-id"}))
		Expect(cfg.Server.Sandbox.WriteAllow).To(Equal([]string{"/var/cache/strangsible"}))
		Expect(cfg.Server.Sandbox.ExecAllow).To(Equal([]string{"/usr/local/bin/foo"}))
	})
})

var _ = Describe("TestLoadSchedules", func() {
	It("resolves project-level and per-playbook schedules", func() {
		serverPath, projectPath, err := writeTree("schedule: \"@every 10m\"\n", projectOne, `
schedule: "*/5 * * * *"        # project-level default for every job
playbooks:
  - name: cron
    playbook: site.yml
    inventory: inventory
  - name: every
    playbook: site.yml
    inventory: inventory
    schedule: "@every 30s"     # robfig descriptor overrides the default
  - name: weekly
    playbook: site.yml
    inventory: inventory
    schedule: "0 3 * * 1"
  - name: inherits
    playbook: site.yml
    inventory: inventory
`)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		tr := cfg.Projects[0]
		Expect(tr.Schedule).To(Equal("*/5 * * * *"))
		want := map[string]string{
			"cron":     "*/5 * * * *",
			"every":    "@every 30s",
			"weekly":   "0 3 * * 1",
			"inherits": "*/5 * * * *",
		}
		for _, pb := range tr.Playbooks {
			Expect(pb.Schedule).To(Equal(want[pb.Name]))
		}
	})
})

var _ = Describe("TestLoadScheduleJitter", func() {
	It("resolves project-level and per-playbook windows with inheritance", func() {
		serverPath, projectPath, err := writeTree("schedule_jitter: 10m\n", projectOne, `
schedule_jitter: 2m
playbooks:
  - name: inherits
    playbook: site.yml
    inventory: inventory
  - name: overrides
    playbook: site.yml
    inventory: inventory
    schedule_jitter: 30s
  - name: disabled
    playbook: site.yml
    inventory: inventory
    schedule_jitter: 0s
`)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(*cfg.Server.ScheduleJitter).To(Equal(10 * time.Minute))

		tr := cfg.Projects[0]
		Expect(tr.ScheduleJitter).NotTo(BeNil())
		Expect(*tr.ScheduleJitter).To(Equal(2 * time.Minute))

		want := map[string]time.Duration{
			"inherits":  2 * time.Minute,  // project-level window
			"overrides": 30 * time.Second, // playbook-level override
			"disabled":  0,                // 0s disables jittering
		}
		for _, pb := range tr.Playbooks {
			Expect(pb.ScheduleJitter).NotTo(BeNil(), pb.Name)
			Expect(*pb.ScheduleJitter).To(Equal(want[pb.Name]), pb.Name)
		}
	})

	It("keeps the window unset when no level sets one", func() {
		serverPath, projectPath, err := writeTree("schedule_jitter: 7m\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(*cfg.Server.ScheduleJitter).To(Equal(7 * time.Minute))
		// Nil means "inherit": the job provider falls back to the project's
		// window and ultimately the server's schedule_jitter.
		Expect(cfg.Projects[0].ScheduleJitter).To(BeNil())
		Expect(cfg.Projects[0].Playbooks[0].ScheduleJitter).To(BeNil())
	})

	It("templates the window like the schedule", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir, Vars: map[string]string{"Window": "90s"}}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
schedule_jitter: "{{ .Window }}"
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)).To(Succeed())
		tr, err := LoadProject(spec, dir, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.ScheduleJitter).NotTo(BeNil())
		Expect(*tr.ScheduleJitter).To(Equal(90 * time.Second))
		Expect(*tr.Playbooks[0].ScheduleJitter).To(Equal(90 * time.Second))
	})

	cases := []struct {
		name        string
		server      string
		strangsible string
		want        string
	}{
		{
			name:        "negative server window",
			server:      "schedule_jitter: -5m\n",
			strangsible: strangsibleMinimal,
			want:        "server: schedule_jitter must not be negative",
		},
		{
			name:        "negative project window",
			strangsible: "schedule_jitter: -5m\nplaybooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n",
			want:        "schedule_jitter must not be negative",
		},
		{
			name:        "invalid project window",
			strangsible: "schedule_jitter: soon\nplaybooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n",
			want:        "schedule_jitter",
		},
		{
			name:        "negative playbook window",
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n    schedule_jitter: -1s\n",
			want:        "schedule_jitter must not be negative",
		},
		{
			name:        "invalid playbook window",
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n    schedule_jitter: soon\n",
			want:        "schedule_jitter",
		},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			serverPath, projectPath, err := writeTree(tc.server, projectOne, tc.strangsible)
			Expect(err).NotTo(HaveOccurred())
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(tc.want))
		})
	}
})

var _ = Describe("TestLoadScheduleErrors", func() {
	cases := []struct {
		name        string
		strangsible string
		want        string
	}{
		{
			name: "invalid cron field",
			strangsible: `schedule: "60 * * * *"
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`,
			want: "invalid schedule",
		},
		{
			name: "invalid playbook schedule",
			strangsible: `playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    schedule: "@off"
`,
			want: "invalid schedule",
		},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			serverPath, projectPath, err := writeTree("", projectOne, tc.strangsible)
			Expect(err).NotTo(HaveOccurred())
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(tc.want))
		})
	}
})

var _ = Describe("TestLoadProjectTemplating", func() {
	It("substitutes branch and name variables", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
working_dir: work/{{ .Branch }}
playbooks:
  - name: site
    playbook: "{{ .Name }}.yml"
    inventory: inventories/{{ .Branch }}.ini
`)).To(Succeed())
		tr, err := LoadProject(spec, dir, map[string]string{"Name": "one", "Branch": "main"}, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.WorkingDir).To(Equal(filepath.Join(dir, "work", "main")))
		pb := tr.Playbooks[0]
		Expect(pb.Playbook).To(Equal("one.yml"))
		Expect(pb.Inventory).To(Equal("inventories/main.ini"))
	})

	It("passes plain strings through", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), strangsibleMinimal)).To(Succeed())
		tr, err := LoadProject(spec, dir, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		pb := tr.Playbooks[0]
		Expect(pb.Playbook).To(Equal("site.yml"))
		Expect(pb.Inventory).To(Equal("inventory"))
	})

	It("substitutes vars declared in project.yml", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir, Vars: map[string]string{"Environment": "prod"}}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventories/{{ .Environment }}.ini
`)).To(Succeed())
		tr, err := LoadProject(spec, dir, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.Vars).To(HaveKeyWithValue("Environment", "prod"))
		pb := tr.Playbooks[0]
		Expect(pb.Inventory).To(Equal("inventories/prod.ini"))
	})

	It("loads vars from project.yml end to end", func() {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n",
			"projects:\n  - name: one\n    path: __TARGET__\n    vars:\n      Environment: prod\n",
			`
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventories/{{ .Environment }}.ini
`)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Projects[0].Vars).To(HaveKeyWithValue("Environment", "prod"))
		Expect(cfg.Projects[0].Playbooks[0].Inventory).To(Equal("inventories/prod.ini"))
	})

	It("renders the built-in Branch as empty for projects without a ref", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: "{{ .Branch }}"
`)).To(Succeed())
		_, err := LoadProject(spec, dir, nil, nil)
		// The template resolves (Branch renders empty); the empty inventory
		// is rejected by the usual validation, not by the template engine.
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("needs an inventory"))
	})

	It("rejects an unknown template variable", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: "{{ .Nope }}.ini"
`)).To(Succeed())
		_, err := LoadProject(spec, dir, map[string]string{"Branch": "main"}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("inventory"))
	})

	It("rejects a branch that renders to an empty inventory", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: "{{ .Branch }}"
`)).To(Succeed())
		_, err := LoadProject(spec, dir, map[string]string{"Branch": ""}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("needs an inventory"))
	})
})

var _ = Describe("TestLoadProjectSecretTemplating", func() {
	It("renders {{ .Secrets.<name> }} in the templated fields", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: "{{ .Secrets.playbook }}.yml"
    inventory: "inventories/{{ .Secrets.env }}.ini"
`)).To(Succeed())
		tr, err := LoadProject(spec, dir, nil, map[string]string{
			"playbook": "site", "env": "prod",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.Playbooks[0].Playbook).To(Equal("site.yml"))
		Expect(tr.Playbooks[0].Inventory).To(Equal("inventories/prod.ini"))
	})

	It("renders secrets in working_dir and schedule", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
working_dir: "{{ .Secrets.wd }}"
schedule: "{{ .Secrets.cron }}"
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)).To(Succeed())
		tr, err := LoadProject(spec, dir, nil, map[string]string{
			"wd": "playbooks", "cron": "0 5 * * *",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.WorkingDir).To(Equal(filepath.Join(dir, "playbooks")))
		Expect(tr.Schedule).To(Equal("0 5 * * *"))
	})

	It("fails when the project has no stored secrets", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: "{{ .Secrets.db }}.yml"
    inventory: inventory
`)).To(Succeed())
		_, err := LoadProject(spec, dir, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no entry for key"))
	})

	It("fails when the referenced secret is not stored", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: "{{ .Secrets.db }}.yml"
    inventory: inventory
`)).To(Succeed())
		_, err := LoadProject(spec, dir, nil, map[string]string{"other": "x"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no entry for key"))
	})

	It("rejects the removed secrets: declaration", func() {
		dir := GinkgoT().TempDir()
		spec := ProjectSpec{Name: "one", Path: dir}

		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    secrets: [db]
`)).To(Succeed())
		_, err := LoadProject(spec, dir, nil, nil)
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("TestValidSecretName", func() {
	It("accepts the same characters as a playbook name", func() {
		Expect(ValidSecretName("db_creds")).To(BeTrue())
		Expect(ValidSecretName("api-token")).To(BeTrue())
		Expect(ValidSecretName("cert.1")).To(BeTrue())
		Expect(ValidSecretName("A1")).To(BeTrue())
	})

	It("rejects empty, leading punctuation and other characters", func() {
		Expect(ValidSecretName("")).To(BeFalse())
		Expect(ValidSecretName(".hidden")).To(BeFalse())
		Expect(ValidSecretName("-lead")).To(BeFalse())
		Expect(ValidSecretName("has space")).To(BeFalse())
		Expect(ValidSecretName("has/slash")).To(BeFalse())
	})
})

var _ = Describe("TestLoadErrors", func() {
	const (
		serverOK  = `listen_addr: ":9000"`
		projectOK = "projects:\n  - name: one\n    path: __TARGET__\n"
		strOK     = "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n"
	)

	cases := []struct {
		name        string
		server      string
		project     string
		strangsible string
		want        string
	}{
		{
			name:        "empty project",
			server:      serverOK,
			project:     "projects: []\n",
			strangsible: strOK,
			want:        "projects is required",
		},
		{
			name:        "project without name",
			server:      serverOK,
			project:     "projects:\n  - path: x\n",
			strangsible: strOK,
			want:        "needs a name",
		},
		{
			name:        "project without path",
			server:      serverOK,
			project:     "projects:\n  - name: one\n",
			strangsible: strOK,
			want:        "needs a path",
		},
		{
			name:        "duplicate project name",
			server:      serverOK,
			project:     "projects:\n  - name: one\n    path: a\n  - name: one\n    path: b\n",
			strangsible: strOK,
			want:        "duplicate project name",
		},
		{
			name:        "missing .strangsible.yml",
			server:      serverOK,
			project:     projectOK,
			strangsible: "",
			want:        "read",
		},
		{
			name:        "missing playbooks",
			server:      serverOK,
			project:     projectOK,
			strangsible: "working_dir: playbooks\n",
			want:        "playbooks is required",
		},
		{
			name:        "old flat playbook list",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - site.yml\ninventory: inventory\n",
			want:        "cannot unmarshal",
		},
		{
			name:        "old top-level inventory",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\ninventory: inventory\n",
			want:        "field inventory not found",
		},
		{
			name:        "unknown option",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inv\n    options:\n      user: bob\n      nope: true\n",
			want:        "field nope not found",
		},
		{
			name:        "playbook without name",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - playbook: site.yml\n    inventory: inventory\n",
			want:        "needs a name",
		},
		{
			name:        "invalid playbook name",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: ../site\n    playbook: site.yml\n    inventory: inventory\n",
			want:        "invalid playbook name",
		},
		{
			name:        "duplicate playbook name",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n  - name: site\n    playbook: dns.yml\n    inventory: inventory\n",
			want:        "duplicate playbook name",
		},
		{
			name:        "missing playbook file",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    inventory: inventory\n",
			want:        "needs a playbook file",
		},
		{
			name:        "missing inventory",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n",
			want:        "needs an inventory",
		},
		{
			name:        "invalid log level",
			server:      "log_level: verbose\n",
			project:     projectOK,
			strangsible: strOK,
			want:        "log_level",
		},
		{
			name:        "invalid river log level",
			server:      "river_logs:\n  level: verbose\n",
			project:     projectOK,
			strangsible: strOK,
			want:        "river_logs.level",
		},
		{
			name:        "invalid database log level",
			server:      "database_logs:\n  level: verbose\n",
			project:     projectOK,
			strangsible: strOK,
			want:        "database_logs.level",
		},
		{
			name:        "invalid host key policy",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n    options:\n      ssh:\n        enabled: true\n        host_key_policy: nope\n",
			want:        "host_key_policy",
		},
		{
			name:        "ca policy without ca files",
			server:      serverOK,
			project:     projectOK,
			strangsible: "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n    options:\n      ssh:\n        enabled: true\n        host_key_policy: ca\n",
			want:        "ca requires",
		},
		{
			name:        "vars key shadows a built-in",
			server:      serverOK,
			project:     "projects:\n  - name: one\n    path: __TARGET__\n    vars:\n      Branch: main\n",
			strangsible: strOK,
			want:        "reserved",
		},
		{
			name:        "invalid vars key",
			server:      serverOK,
			project:     "projects:\n  - name: one\n    path: __TARGET__\n    vars:\n      \"has space\": x\n",
			strangsible: strOK,
			want:        "invalid vars key",
		},
		{
			name:        "unknown role in project roles",
			server:      serverOK,
			project:     "projects:\n  - name: one\n    path: __TARGET__\n    roles:\n      ops: superuser\n",
			strangsible: strOK,
			want:        `roles group "ops"`,
		},
	}

	for _, tc := range cases {
		It(tc.name, func() {
			serverPath, projectPath, err := writeTree(tc.server, tc.project, tc.strangsible)
			Expect(err).NotTo(HaveOccurred())
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(tc.want))
		})
	}

	It("missing server file", func() {
		_, err := Load(filepath.Join(GinkgoT().TempDir(), "server.yml"), "project.yml")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("TestLoadRelativeProjectPath", func() {
	// A project path relative to the project file's directory resolves
	// against that directory, not the working directory.
	It("resolves a relative project path against the project directory", func() {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", "projects:\n  - name: one\n    path: proj\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Projects[0].Path).To(Equal(filepath.Join(filepath.Dir(projectPath), "proj")))
	})
})

var _ = Describe("TestConfigTarget", func() {
	It("finds projects by name", func() {
		cfg := Config{Projects: []ProjectConfig{{Name: "a"}, {Name: "b"}}}
		_, ok := cfg.Project("b")
		Expect(ok).To(BeTrue())
		_, ok = cfg.Project("c")
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("TestLoadServerAuthDisable", func() {
	It("defaults auth_disable to false", func() {
		serverPath, _, err := writeTree("listen_addr: \":9000\"\n", "projects: []\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := LoadServer(serverPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.AuthDisable).To(BeFalse())
	})

	It("loads auth_disable from server.yml", func() {
		serverPath, _, err := writeTree("auth_disable: true\n", "projects: []\n", strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := LoadServer(serverPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.AuthDisable).To(BeTrue())
	})
})

var _ = Describe("TestLoadProjectRoles", func() {
	It("loads per-project group-to-role mappings", func() {
		serverPath, projectPath, err := writeTree("", `
projects:
  - name: one
    path: __TARGET__
    roles:
      ops: admin
      devs: viewer
`, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())

		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Projects[0].Roles).To(Equal(map[string]string{"ops": "admin", "devs": "viewer"}))
	})

	It("accepts projects without a roles block", func() {
		serverPath, projectPath, err := writeTree("", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Projects[0].Roles).To(BeEmpty())
	})
})

// testKeyPEM returns an unencrypted ed25519 private key in PEM form.
func testKeyPEM() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(block)), nil
}

var _ = Describe("TestLoadSSHKeys", func() {
	It("loads inline and file-based keys into the resolved project", func() {
		material, err := testKeyPEM()
		Expect(err).NotTo(HaveOccurred())
		inline := strings.ReplaceAll(strings.TrimSpace(material), "\n", "\n          ")
		serverPath, projectPath, err := writeTree("", fmt.Sprintf(`
projects:
  - name: one
    path: __TARGET__
    ssh:
      static_keys:
      - name: inline
        private_key: |
          %s
      - name: from_file
        private_key_file: keys/id_ed25519
`, inline), strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		dir := filepath.Dir(projectPath)
		Expect(writeFile(filepath.Join(dir, "keys", "id_ed25519"), material)).To(Succeed())

		config, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(config.Projects).To(HaveLen(1))
		keys := config.Projects[0].SSHKeys
		Expect(keys).To(HaveLen(2))
		Expect(keys[0].Name).To(Equal("inline"))
		Expect(keys[0].PrivateKeyFile).To(BeEmpty())
		Expect(strings.TrimSpace(keys[0].PrivateKey)).To(Equal(strings.TrimSpace(material)))
		Expect(keys[1].Name).To(Equal("from_file"))
		// File-based keys keep their resolved absolute path so a playbook
		// can reference them by name and read the key when it dials.
		Expect(keys[1].PrivateKeyFile).To(Equal(filepath.Join(dir, "keys", "id_ed25519")))
		Expect(strings.TrimSpace(keys[1].PrivateKey)).To(Equal(strings.TrimSpace(material)))
	})

	It("rejects invalid key declarations", func() {
		tests := []struct {
			name     string
			project  string
			contains string
		}{
			{"missing name", "ssh:\n      static_keys:\n        - private_key: abc\n", "needs a name"},
			{"duplicate name", "ssh:\n      static_keys:\n        - name: dup\n          private_key: abc\n        - name: dup\n          private_key: abc\n", "duplicate ssh key name"},
			{"both sources", "ssh:\n      static_keys:\n        - name: both\n          private_key: abc\n          private_key_file: key.pem\n", "exactly one"},
			{"no material", "ssh:\n      static_keys:\n        - name: empty\n", "exactly one"},
			{"bad PEM", "ssh:\n      static_keys:\n        - name: bad\n          private_key: nope\n", "ssh.static_keys[0] (\"bad\")"},
			{"missing file", "ssh:\n      static_keys:\n        - name: missing\n          private_key_file: keys/nope\n", "read private key"},
		}
		for _, tc := range tests {
			project := "projects:\n  - name: one\n    path: __TARGET__\n    " + tc.project
			serverPath, projectPath, err := writeTree("", project, strangsibleMinimal)
			Expect(err).NotTo(HaveOccurred())
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred(), tc.name)
			Expect(err.Error()).To(ContainSubstring(tc.contains), tc.name)
		}
	})
})

var _ = Describe("TestHostKeyPolicyValid", func() {
	It("accepts the known policies and rejects others", func() {
		valid := []HostKeyPolicy{PolicyKnownHosts, PolicyAPI, PolicyCA, PolicyAuto, PolicyInsecure}
		for _, p := range valid {
			Expect(p.Valid()).To(BeTrue())
		}
		Expect((HostKeyPolicy("nope")).Valid()).To(BeFalse())
		Expect((HostKeyPolicy("")).Valid()).To(BeFalse())
	})
})

// writeTouch creates an empty file under dir so a declared config path
// passes the load-time existence check. Only private keys need parseable
// content; the resolvers just stat the other files.
func writeTouch(dir, rel string) string {
	path := filepath.Join(dir, rel)
	Expect(writeFile(path, "")).To(Succeed())
	return path
}

// projectSSHLabels declares one file-backed key, an internal certificate CA
// and two host-key sources; the tests reference them by label only.
const projectSSHLabels = `
projects:
  - name: one
    path: __TARGET__
    ssh:
      static_keys:
        - name: deploy
          private_key_file: keys/id_ed25519
      user_cas:
        - name: lab
          backend: internal
          principals: [ubuntu]
          internal:
            ca_key_file: ca/id_ed25519_ca
      host_cas:
        - name: gh
          known_hosts_file: known_hosts
        - name: hosts
          ca_files: [hosts_ca.pub]
`

// writeLabelFiles writes the key material and touches the other declared
// files of projectSSHLabels, returning the server and project paths plus
// the resolved absolute paths of every declared file.
func writeLabelFiles(server, project, strangsible string) (string, string, map[string]string) {
	serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", project, strangsible)
	Expect(err).NotTo(HaveOccurred())
	dir := filepath.Dir(projectPath)
	material, err := testKeyPEM()
	Expect(err).NotTo(HaveOccurred())
	Expect(writeFile(filepath.Join(dir, "keys", "id_ed25519"), material)).To(Succeed())
	return serverPath, projectPath, map[string]string{
		"key":      filepath.Join(dir, "keys", "id_ed25519"),
		"ca":       writeTouch(dir, "ca/id_ed25519_ca"),
		"kh":       writeTouch(dir, "known_hosts"),
		"hosts_ca": writeTouch(dir, "hosts_ca.pub"),
	}
}

var _ = Describe("TestLoadSSHNameReferences", func() {
	It("resolves private key and certificate labels into the runtime config", func() {
		strangsible := `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        enabled: true
        private_key: deploy
        host_key_policy: auto
`
		serverPath, projectPath, paths := writeLabelFiles("", projectSSHLabels, strangsible)
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("one")
		Expect(ok).To(BeTrue())
		Expect(project.Playbooks).To(HaveLen(1))
		ssh := project.Playbooks[0].Options.SSH
		Expect(ssh.PrivateKeyFile).To(Equal(paths["key"]))
		// No certificate configured: no cert is attached.
		Expect(ssh.Certificate).To(BeNil())
		// The auto policy trusts the database, so no verification files.
		Expect(ssh.KnownHostsFile).To(BeEmpty())
		Expect(ssh.CAFiles).To(BeEmpty())
	})

	It("resolves a certificate label into the runtime config (ephemeral subject key)", func() {
		strangsible := `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        enabled: true
        certificate: lab
        host_key_policy: auto
`
		serverPath, projectPath, paths := writeLabelFiles("", projectSSHLabels, strangsible)
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("one")
		Expect(ok).To(BeTrue())
		Expect(project.Playbooks).To(HaveLen(1))
		ssh := project.Playbooks[0].Options.SSH
		// Certificate mode generates an ephemeral subject key per refresh; no
		// static key file is loaded.
		Expect(ssh.PrivateKeyFile).To(BeEmpty())
		cert := ssh.Certificate
		Expect(cert).NotTo(BeNil())
		Expect(cert.Backend).To(Equal(CertificateInternal))
		Expect(cert.TTL).To(Equal(10 * time.Minute))
		Expect(cert.KeyIDPrefix).To(Equal("strangsible"))
		Expect(cert.Internal.CAKeyFile).To(Equal(paths["ca"]))
		Expect(cert.Principals).To(ConsistOf("ubuntu"))
		// The auto policy trusts the database, so no verification files.
		Expect(ssh.KnownHostsFile).To(BeEmpty())
		Expect(ssh.CAFiles).To(BeEmpty())
	})

	It("resolves host_key labels for the known_hosts and ca policies", func() {
		strangsible := `
playbooks:
  - name: kh
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        host_key_policy: known_hosts
        host_key: gh
  - name: ca
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        host_key_policy: ca
        host_key: hosts
`
		serverPath, projectPath, paths := writeLabelFiles("", projectSSHLabels, strangsible)
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, _ := cfg.Project("one")
		khPB, ok := project.Playbook("kh")
		Expect(ok).To(BeTrue())
		Expect(khPB.Options.SSH.KnownHostsFile).To(Equal(paths["kh"]))
		Expect(khPB.Options.SSH.CAFiles).To(BeEmpty())
		caPB, ok := project.Playbook("ca")
		Expect(ok).To(BeTrue())
		Expect(caPB.Options.SSH.KnownHostsFile).To(BeEmpty())
		Expect(caPB.Options.SSH.CAFiles).To(ConsistOf(paths["hosts_ca"]))
	})

	It("merges project-level and playbook-level SSH labels", func() {
		strangsible := `
options:
  ssh:
    private_key: deploy
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        host_key: gh
        host_key_policy: known_hosts
`
		serverPath, projectPath, paths := writeLabelFiles("", projectSSHLabels, strangsible)
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, _ := cfg.Project("one")
		ssh := project.Playbooks[0].Options.SSH
		Expect(ssh.PrivateKeyFile).To(Equal(paths["key"]))
		Expect(ssh.KnownHostsFile).To(Equal(paths["kh"]))
	})

	It("rejects the removed vault backend", func() {
		project := `
projects:
  - name: one
    path: __TARGET__
    ssh:
      user_cas:
        - name: lab
          backend: vault
          ttl: 15m
          key_id_prefix: lab
          internal:
            ca_key_file: /etc/strangsible/ca.pem
`
		serverPath, projectPath, _ := writeTree("", project, strangsibleMinimal)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backend must be"))
		Expect(err.Error()).To(ContainSubstring("vault"))
	})

	It("hard-rejects file paths in .strangsible.yml", func() {
		strangsible := `
options:
  ssh:
    private_key_file: keys/id_ed25519
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`
		serverPath, projectPath, _ := writeLabelFiles("", projectSSHLabels, strangsible)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("private_key_file"))
	})

	It("hard-rejects a certificate block in .strangsible.yml", func() {
		strangsible := `
options:
  ssh:
    private_key: deploy
    certificate:
      backend: internal
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`
		serverPath, projectPath, _ := writeLabelFiles("", projectSSHLabels, strangsible)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cannot unmarshal"))
	})

	It("rejects a static private key when using a certificate (dynamic subject key only)", func() {
		strangsible := `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      ssh:
        private_key: deploy
        certificate: lab
`
		serverPath, projectPath, _ := writeLabelFiles("", projectSSHLabels, strangsible)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ephemeral subject key"))
	})
})

var _ = Describe("TestLoadProjectSSHCertValidation", func() {
	cases := []struct {
		name     string
		block    string
		files    []string
		contains string
	}{
		{
			name:     "nameless entry",
			block:    "ssh:\n      user_cas:\n        - backend: internal\n          internal:\n            ca_key_file: ca/ca\n",
			contains: "needs a name",
		},
		{
			name:     "duplicate name",
			block:    "ssh:\n      user_cas:\n        - name: dup\n          backend: internal\n          internal:\n            ca_key_file: ca/ca\n        - name: dup\n          backend: internal\n          internal:\n            ca_key_file: ca/ca\n",
			files:    []string{"ca/ca"},
			contains: "duplicate certificate name",
		},
		{
			name:     "unknown backend",
			block:    "ssh:\n      user_cas:\n        - name: ca\n          backend: other\n",
			contains: "backend must be",
		},
		{
			name:     "ttl is not a duration",
			block:    "ssh:\n      user_cas:\n        - name: ca\n          backend: internal\n          ttl: abc\n          internal:\n            ca_key_file: ca/ca\n",
			contains: "not a duration",
		},
		{
			name:     "ttl out of bounds",
			block:    "ssh:\n      user_cas:\n        - name: ca\n          backend: internal\n          ttl: 10s\n          internal:\n            ca_key_file: ca/ca\n",
			contains: "between 1m and 24h",
		},
		{
			name:     "internal without ca key",
			block:    "ssh:\n      user_cas:\n        - name: ca\n          backend: internal\n",
			contains: "requires internal.ca_key_file",
		},
		{
			name:     "missing ca key file",
			block:    "ssh:\n      user_cas:\n        - name: ca\n          backend: internal\n          internal:\n            ca_key_file: ca/missing\n",
			contains: "ca_key_file",
		},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			project := "projects:\n  - name: one\n    path: __TARGET__\n    " + tc.block
			serverPath, projectPath, err := writeTree("", project, strangsibleMinimal)
			Expect(err).NotTo(HaveOccurred())
			dir := filepath.Dir(projectPath)
			for _, f := range tc.files {
				writeTouch(dir, f)
			}
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred(), tc.name)
			Expect(err.Error()).To(ContainSubstring(tc.contains), tc.name)
		})
	}
})

var _ = Describe("TestLoadProjectSSHHostKeyValidation", func() {
	cases := []struct {
		name     string
		block    string
		files    []string
		contains string
	}{
		{
			name:     "nameless entry",
			block:    "ssh:\n      host_cas:\n        - known_hosts_file: known_hosts\n",
			contains: "needs a name",
		},
		{
			name:     "duplicate name",
			block:    "ssh:\n      host_cas:\n        - name: dup\n          known_hosts_file: known_hosts\n        - name: dup\n          ca_files: [ca.pub]\n",
			files:    []string{"known_hosts"},
			contains: "duplicate host key name",
		},
		{
			name:     "empty entry",
			block:    "ssh:\n      host_cas:\n        - name: empty\n",
			contains: "needs a known_hosts_file or ca_files",
		},
		{
			name:     "missing known_hosts file",
			block:    "ssh:\n      host_cas:\n        - name: gh\n          known_hosts_file: known_hosts\n",
			contains: "known_hosts_file",
		},
		{
			name:     "missing ca file",
			block:    "ssh:\n      host_cas:\n        - name: hosts\n          ca_files: [missing.pub]\n",
			contains: "ca_files",
		},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			project := "projects:\n  - name: one\n    path: __TARGET__\n    " + tc.block
			serverPath, projectPath, err := writeTree("", project, strangsibleMinimal)
			Expect(err).NotTo(HaveOccurred())
			dir := filepath.Dir(projectPath)
			for _, f := range tc.files {
				writeTouch(dir, f)
			}
			_, err = Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred(), tc.name)
			Expect(err.Error()).To(ContainSubstring(tc.contains), tc.name)
		})
	}
})

var _ = Describe("TestLoadSSHLabelErrors", func() {
	cases := []struct {
		name     string
		ssh      string
		contains string
	}{
		{
			name:     "unknown private key label",
			ssh:      "private_key: nope\n",
			contains: "not declared in project.yml ssh.static_keys",
		},
		{
			name:     "unknown certificate label",
			ssh:      "certificate: nope\n",
			contains: "not declared in project.yml ssh.user_cas",
		},
		{
			name:     "certificate with private key is rejected (dynamic subject key only)",
			ssh:      "private_key: deploy\n        certificate: lab\n",
			contains: "ephemeral subject key",
		},
		{
			name:     "certificate with agent",
			ssh:      "use_agent: true\n        certificate: lab\n",
			contains: "does not support ssh.use_agent",
		},
		{
			name:     "unknown host key label",
			ssh:      "host_key: nope\n        host_key_policy: known_hosts\n",
			contains: "not declared in project.yml ssh.host_cas",
		},
		{
			name:     "known_hosts policy without host_key",
			ssh:      "host_key_policy: known_hosts\n",
			contains: "requires ssh.host_key",
		},
		{
			name:     "ca policy without ca files",
			ssh:      "host_key_policy: ca\n        host_key: gh\n",
			contains: "requires ssh.host_key",
		},
		{
			name:     "host_key under the auto policy",
			ssh:      "host_key_policy: auto\n        host_key: gh\n",
			contains: "only used by",
		},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			strangsible := "playbooks:\n  - name: site\n    playbook: site.yml\n    inventory: inventory\n    options:\n      ssh:\n        enabled: true\n        " +
				tc.ssh + "\n"
			serverPath, projectPath, _ := writeLabelFiles("", projectSSHLabels, strangsible)
			_, err := Load(serverPath, projectPath)
			Expect(err).To(HaveOccurred(), tc.name)
			Expect(err.Error()).To(ContainSubstring(tc.contains), tc.name)
		})
	}
})

var _ = Describe("TestLoadGitSyncInterval", func() {
	It("parses a positive sync_interval", func() {
		projectYAML := `
projects:
  - name: one
    path: __TARGET__
    git:
      url: https://example.com/one.git
      branch: main
      sync_interval: 15m
`
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectYAML, "")
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("one")
		Expect(ok).To(BeTrue())
		Expect(project.Git.SyncInterval).To(Equal(15 * time.Minute))
	})

	It("leaves sync_interval unset when the git block omits it", func() {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectGit, "")
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("one")
		Expect(ok).To(BeTrue())
		Expect(project.Git.SyncInterval).To(BeZero())
	})

	var _ = Describe("TestLoadGitSubmodulesSync", func() {
		It("parses submodules_sync: true", func() {
			projectYAML := `
projects:
  - name: one
    path: __TARGET__
    git:
      url: https://example.com/one.git
      branch: main
      submodules_sync: true
`
			serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectYAML, "")
			Expect(err).NotTo(HaveOccurred())
			cfg, err := Load(serverPath, projectPath)
			Expect(err).NotTo(HaveOccurred())
			project, ok := cfg.Project("one")
			Expect(ok).To(BeTrue())
			Expect(project.Git.SubmodulesSync).To(BeTrue())
		})

		It("leaves submodules_sync off when the git block omits it", func() {
			serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectGit, "")
			Expect(err).NotTo(HaveOccurred())
			cfg, err := Load(serverPath, projectPath)
			Expect(err).NotTo(HaveOccurred())
			project, ok := cfg.Project("one")
			Expect(ok).To(BeTrue())
			Expect(project.Git.SubmodulesSync).To(BeFalse())
		})
	})

	It("rejects a negative sync_interval", func() {
		projectYAML := `
projects:
  - name: one
    path: __TARGET__
    git:
      url: https://example.com/one.git
      sync_interval: -5m
`
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectYAML, "")
		Expect(err).NotTo(HaveOccurred())
		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("sync_interval"))
	})
})

var _ = Describe("TestLoadGitSSHKeyWarning", func() {
	writeProject := func(sshKeyLine string) (string, string) {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", fmt.Sprintf(`
projects:
  - name: one
    path: __TARGET__
    ssh:
      static_keys:
      - name: deploy
        private_key_file: keys/deploy
    git:
      url: git@example.com:one.git
      branch: main
%s
`, sshKeyLine), "")
		Expect(err).NotTo(HaveOccurred())
		material, err := testKeyPEM()
		Expect(err).NotTo(HaveOccurred())
		Expect(writeFile(filepath.Join(filepath.Dir(projectPath), "keys", "deploy"), material)).To(Succeed())
		return serverPath, projectPath
	}

	It("warns when git.ssh_key is not one of ssh.static_keys", func() {
		// The key may live only in the database (added via the API or
		// imported), so this is a warning, not a fatal configuration error.
		serverPath, projectPath := writeProject("      ssh_key: ops")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Warnings).To(ContainElement(ContainSubstring(`ssh_key "ops" is not one of the project's ssh.static_keys`)))
	})

	It("does not warn when git.ssh_key names a static key", func() {
		serverPath, projectPath := writeProject("      ssh_key: deploy")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Warnings).To(BeEmpty())
	})

	It("does not warn when git.ssh_key is unset", func() {
		serverPath, projectPath := writeProject("")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Warnings).To(BeEmpty())
	})
})

// testHostPublicKey returns an ed25519 public key in authorized_keys form.
func testHostPublicKey() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	sshPub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))), nil
}

var _ = Describe("TestLoadKnownHostKeys", func() {
	const ghKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl github.example"

	writeProject := func(projectYAML string) (string, string) {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectYAML, "")
		Expect(err).NotTo(HaveOccurred())
		return serverPath, projectPath
	}

	It("merges the well-known host keys into every git-backed project", func() {
		serverPath, projectPath := writeProject(fmt.Sprintf(`
ssh:
  known_host_keys:
    - host: github.com
      public_key: %s
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
  - name: netbsd
    path: __TARGET__
    git:
      url: git@github.com:me/netbsd.git
      branch: main
`, ghKey))
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		for _, name := range []string{"homelab", "netbsd"} {
			project, ok := cfg.Project(name)
			Expect(ok).To(BeTrue(), name)
			Expect(project.Git.HostKeys).To(HaveLen(1))
			Expect(project.Git.HostKeys[0].Host).To(Equal("github.com"))
			Expect(project.Git.HostKeys[0].PublicKey).To(Equal(ghKey))
		}
	})

	It("keeps the project's own host keys and skips exact duplicates", func() {
		other, err := testHostPublicKey()
		Expect(err).NotTo(HaveOccurred())
		third, err := testHostPublicKey()
		Expect(err).NotTo(HaveOccurred())
		serverPath, projectPath := writeProject(fmt.Sprintf(`
ssh:
  known_host_keys:
    - host: github.com
      public_key: %s
    - host: gitlab.com
      public_key: %s
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
      host_keys:
        - host: github.com
          public_key: %s
        - host: bitbucket.org
          public_key: %s
`, ghKey, other, ghKey, third))
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("homelab")
		Expect(ok).To(BeTrue())
		// The project already declares github.com with the same key, so the
		// duplicate is skipped and only gitlab.com is appended.
		Expect(project.Git.HostKeys).To(ConsistOf(
			GitHostKeySpec{Host: "github.com", PublicKey: ghKey},
			GitHostKeySpec{Host: "bitbucket.org", PublicKey: third},
			GitHostKeySpec{Host: "gitlab.com", PublicKey: other},
		))
	})

	It("rejects a project declaring the same host with a different key", func() {
		other, err := testHostPublicKey()
		Expect(err).NotTo(HaveOccurred())
		serverPath, projectPath := writeProject(fmt.Sprintf(`
ssh:
  known_host_keys:
    - host: github.com
      public_key: %s
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
      host_keys:
        - host: github.com
          public_key: %s
`, ghKey, other))
		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("duplicate git host key"))
	})

	It("leaves projects without a git block untouched", func() {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", fmt.Sprintf(`
ssh:
  known_host_keys:
    - host: github.com
      public_key: %s
projects:
  - name: local
    path: __TARGET__
`, ghKey), strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("local")
		Expect(ok).To(BeTrue())
		Expect(project.Git.HostKeys).To(BeEmpty())
	})

	It("rejects a well-known entry without a host", func() {
		serverPath, projectPath := writeProject(`
ssh:
  known_host_keys:
    - public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
`)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ssh.known_host_keys[0] needs a host"))
	})

	It("rejects a well-known entry with an unparseable public key", func() {
		serverPath, projectPath := writeProject(`
ssh:
  known_host_keys:
    - host: github.com
      public_key: not-a-key
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
`)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ssh.known_host_keys[0]"))
		Expect(err.Error()).To(ContainSubstring("parse public key"))
	})
})

var _ = Describe("TestLoadSharedSSHCertificates", func() {
	writeProject := func(projectYAML, strangsible string) (string, string) {
		serverPath, projectPath, err := writeTree("listen_addr: \":9000\"\n", projectYAML, strangsible)
		Expect(err).NotTo(HaveOccurred())
		return serverPath, projectPath
	}

	It("merges the shared user CAs into every project", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: main_ca
      backend: internal
      principals: [kakwa]
      internal:
        ca_key_file: ca/user_ca
projects:
  - name: homelab
    path: __TARGET__
    git:
      url: git@github.com:me/homelab.git
      branch: main
  - name: local
    path: __TARGET__
`, strangsibleMinimal)
		writeTouch(filepath.Dir(projectPath), "ca/user_ca")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		caKeyFile := filepath.Join(filepath.Dir(projectPath), "ca", "user_ca")
		for _, name := range []string{"homelab", "local"} {
			project, ok := cfg.Project(name)
			Expect(ok).To(BeTrue(), name)
			Expect(project.UserCAs).To(HaveLen(1))
			cert := project.UserCAs[0]
			Expect(cert.Name).To(Equal("main_ca"))
			Expect(cert.Backend).To(Equal(CertificateInternal))
			Expect(cert.TTL).To(Equal("10m")) // default applied
			Expect(cert.KeyIDPrefix).To(Equal("strangsible"))
			Expect(cert.Principals).To(ConsistOf("kakwa"))
			Expect(cert.Internal.CAKeyFile).To(Equal(caKeyFile))
		}
	})

	It("appends shared entries the project does not declare", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: shared_ca
      backend: internal
      internal:
        ca_key_file: ca/shared_ca
projects:
  - name: site
    path: __TARGET__
    ssh:
      user_cas:
        - name: project_ca
          backend: internal
          internal:
            ca_key_file: ca/project_ca
`, strangsibleMinimal)
		writeTouch(filepath.Dir(projectPath), "ca/shared_ca")
		writeTouch(filepath.Dir(projectPath), "ca/project_ca")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("site")
		Expect(ok).To(BeTrue())
		// The project keeps its own entry first; the shared one is appended.
		Expect(project.UserCAs).To(HaveLen(2))
		Expect(project.UserCAs[0].Name).To(Equal("project_ca"))
		Expect(project.UserCAs[1].Name).To(Equal("shared_ca"))
	})

	It("lets a project entry win over a shared entry with the same name", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: lab
      backend: internal
      internal:
        ca_key_file: ca/shared_ca
projects:
  - name: site
    path: __TARGET__
    ssh:
      user_cas:
        - name: lab
          backend: internal
          ttl: 15m
          internal:
            ca_key_file: ca/project_ca
`, strangsibleMinimal)
		writeTouch(filepath.Dir(projectPath), "ca/shared_ca")
		writeTouch(filepath.Dir(projectPath), "ca/project_ca")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("site")
		Expect(ok).To(BeTrue())
		Expect(project.UserCAs).To(HaveLen(1))
		Expect(project.UserCAs[0].TTL).To(Equal("15m"))
		Expect(project.UserCAs[0].Internal.CAKeyFile).To(
			Equal(filepath.Join(filepath.Dir(projectPath), "ca", "project_ca")))
	})

	It("honours ssh.modes.user_cas: override by ignoring the shared CAs", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: shared_ca
      backend: internal
      internal:
        ca_key_file: ca/shared_ca
projects:
  - name: site
    path: __TARGET__
    ssh:
      modes:
        user_cas: override
      user_cas:
        - name: project_ca
          backend: internal
          internal:
            ca_key_file: ca/project_ca
`, strangsibleMinimal)
		writeTouch(filepath.Dir(projectPath), "ca/shared_ca")
		writeTouch(filepath.Dir(projectPath), "ca/project_ca")
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("site")
		Expect(ok).To(BeTrue())
		Expect(project.UserCAs).To(HaveLen(1))
		Expect(project.UserCAs[0].Name).To(Equal("project_ca"))
	})

	It("rejects an unknown ssh.modes value", func() {
		serverPath, projectPath := writeProject(`
projects:
  - name: site
    path: __TARGET__
    ssh:
      modes:
        user_cas: combine
`, strangsibleMinimal)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ssh.modes.user_cas"))
	})

	It("rejects duplicate names in ssh.user_cas", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: dup
      backend: internal
      internal:
        ca_key_file: ca/ca
    - name: dup
      backend: internal
      internal:
        ca_key_file: ca/ca
projects:
  - name: site
    path: __TARGET__
`, strangsibleMinimal)
		writeTouch(filepath.Dir(projectPath), "ca/ca")
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("duplicate certificate name"))
	})

	It("rejects a shared entry whose ca key file is missing", func() {
		serverPath, projectPath := writeProject(`
ssh:
  user_cas:
    - name: lab
      backend: internal
      internal:
        ca_key_file: ca/missing
projects:
  - name: site
    path: __TARGET__
`, strangsibleMinimal)
		_, err := Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("project: ssh: user_cas[0]"))
		Expect(err.Error()).To(ContainSubstring("ca_key_file"))
	})

	It("leaves projects untouched when no shared certificate is declared", func() {
		serverPath, projectPath := writeProject(`
projects:
  - name: site
    path: __TARGET__
`, strangsibleMinimal)
		cfg, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		project, ok := cfg.Project("site")
		Expect(ok).To(BeTrue())
		Expect(project.UserCAs).To(BeEmpty())
	})
})

var _ = Describe("TestProjectPathContainment", func() {
	load := func(dir, body string) (ProjectConfig, error) {
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), body)).To(Succeed())
		return LoadProject(ProjectSpec{Name: "one", Path: dir}, dir, nil, nil)
	}

	It("rejects an absolute working_dir outside the checkout", func() {
		dir := GinkgoT().TempDir()
		_, err := load(dir, `
working_dir: /etc
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("working_dir"))
		Expect(err.Error()).To(ContainSubstring("escapes project checkout"))
	})

	It("rejects absolute playbook and inventory paths outside the checkout", func() {
		dir := GinkgoT().TempDir()
		for _, field := range []string{"playbook", "inventory"} {
			body := fmt.Sprintf(`
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)
			if field == "playbook" {
				body = strings.Replace(body, "playbook: site.yml", "playbook: /etc/passwd", 1)
			} else {
				body = strings.Replace(body, "inventory: inventory", "inventory: /etc/passwd", 1)
			}
			_, err := load(dir, body)
			Expect(err).To(HaveOccurred(), field)
			Expect(err.Error()).To(ContainSubstring(field))
			Expect(err.Error()).To(ContainSubstring("escapes project checkout"))
		}
	})

	It("rejects '..' in working_dir, playbook and inventory", func() {
		dir := GinkgoT().TempDir()
		for _, tc := range []struct{ field, body, want string }{
			{"working_dir", "working_dir: ../outside", "working_dir"},
			{"playbook", "playbook: sub/../../outside.yml", "playbook"},
			{"inventory", "inventory: ../outside.ini", "inventory"},
		} {
			body := `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`
			if tc.field == "working_dir" {
				body = tc.body + body
			} else {
				body = strings.Replace(body, tc.field+": "+map[string]string{
					"playbook": "site.yml", "inventory": "inventory",
				}[tc.field], tc.body, 1)
			}
			_, err := load(dir, body)
			Expect(err).To(HaveOccurred(), tc.field)
			Expect(err.Error()).To(ContainSubstring(tc.want))
			Expect(err.Error()).To(ContainSubstring("must not contain '..'"))
		}
	})

	It("rejects a symlinked playbook that escapes the checkout", func() {
		dir := GinkgoT().TempDir()
		outside := filepath.Join(filepath.Dir(dir), "outside-"+filepath.Base(dir)+".yml")
		Expect(os.WriteFile(outside, []byte("secret\n"), 0o600)).To(Succeed())
		DeferCleanup(func() { _ = os.Remove(outside) })
		Expect(os.Symlink(outside, filepath.Join(dir, "site.yml"))).To(Succeed())

		_, err := load(dir, `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("symlink"))
	})

	It("rejects a symlinked working_dir that escapes the checkout", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(dir, "real"), 0o700)).To(Succeed())
		Expect(os.Symlink("/etc", filepath.Join(dir, "work"))).To(Succeed())

		_, err := load(dir, `
working_dir: work
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("working_dir"))
		Expect(err.Error()).To(ContainSubstring("symlink"))
	})

	It("rejects a symlinked parent that escapes through a relative inventory", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Symlink("/etc", filepath.Join(dir, "linked"))).To(Succeed())

		_, err := load(dir, `
playbooks:
  - name: site
    playbook: site.yml
    inventory: linked/passwd
`)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("inventory"))
		Expect(err.Error()).To(ContainSubstring("symlink"))
	})

	It("accepts absolute paths and symlinks that stay inside the checkout", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(dir, "work"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "work", "real-inventory"), []byte("[all]\n"), 0o600)).To(Succeed())
		Expect(os.Symlink("real-inventory", filepath.Join(dir, "work", "inventory"))).To(Succeed())

		tr, err := load(dir, fmt.Sprintf(`
working_dir: %s
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`, filepath.Join(dir, "work")))
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.WorkingDir).To(Equal(filepath.Join(dir, "work")))
		Expect(tr.Playbooks[0].Inventory).To(Equal("inventory"))
	})

	It("accepts missing files inside the checkout", func() {
		dir := GinkgoT().TempDir()
		tr, err := load(dir, `
working_dir: work/main
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventories/main.ini
`)
		Expect(err).NotTo(HaveOccurred())
		Expect(tr.WorkingDir).To(Equal(filepath.Join(dir, "work", "main")))
	})

	It("rejects an absolute symlink target, even inside the checkout", func() {
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "real-inventory"), []byte("[all]\n"), 0o600)).To(Succeed())
		Expect(os.Symlink(filepath.Join(dir, "real-inventory"), filepath.Join(dir, "inventory"))).To(Succeed())

		_, err := load(dir, `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("inventory"))
		Expect(err.Error()).To(ContainSubstring("absolute symlink"))
	})

	It("rejects NUL bytes in declared paths", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), strangsibleMinimal)).To(Succeed())
		_, err := CheckedProjectPath(dir, dir, "site\x00.yml", "playbook")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("NUL"))
	})
})

var _ = Describe("TestLoadProjectEnv", func() {
	It("renders templates and secrets and merges playbook env over project env", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
env:
  PROJECT_NAME: "{{ .Name }}"
  SHARED: "from-project-{{ .env }}"
  TOKEN: "{{ .Secrets.api_token }}"
  OVERRIDE_EMPTY: "non-empty"
playbooks:
  - name: first
    playbook: site.yml
    inventory: inventory
  - name: second
    playbook: site.yml
    inventory: inventory
    env:
      SHARED: "from-playbook-{{ .Branch }}"
      EXTRA: "secret-{{ .Secrets.extra }}"
      OVERRIDE_EMPTY: ""
`)).To(Succeed())

		spec := ProjectSpec{
			Name: "demo",
			Path: dir,
			Vars: map[string]string{"env": "prod"},
		}
		proj, err := LoadProject(spec, dir, map[string]string{"Branch": "main"}, map[string]string{
			"api_token": "s3cr3t",
			"extra":     "val",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(proj.Env).To(Equal(map[string]string{
			"PROJECT_NAME":   "demo",
			"SHARED":         "from-project-prod",
			"TOKEN":          "s3cr3t",
			"OVERRIDE_EMPTY": "non-empty",
		}))

		pb1, ok := proj.Playbook("first")
		Expect(ok).To(BeTrue())
		Expect(pb1.Env).To(Equal(map[string]string{
			"PROJECT_NAME":   "demo",
			"SHARED":         "from-project-prod",
			"TOKEN":          "s3cr3t",
			"OVERRIDE_EMPTY": "non-empty",
		}))

		pb2, ok := proj.Playbook("second")
		Expect(ok).To(BeTrue())
		Expect(pb2.Env).To(Equal(map[string]string{
			"PROJECT_NAME":   "demo",
			"SHARED":         "from-playbook-main",
			"TOKEN":          "s3cr3t",
			"EXTRA":          "secret-val",
			"OVERRIDE_EMPTY": "",
		}))
	})

	It("rejects unknown template variables or secrets in env", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
env:
  MISSING: "{{ .Secrets.nope }}"
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
`)).To(Succeed())

		_, err := LoadProject(ProjectSpec{Name: "demo", Path: dir}, dir, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`env["MISSING"]`))
	})

	It("rejects invalid env variable names", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    env:
      "BAD=NAME": "value"
`)).To(Succeed())

		_, err := LoadProject(ProjectSpec{Name: "demo", Path: dir}, dir, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`invalid env variable name`))
	})
})

var _ = Describe("TestPlaybookCLIOptions", func() {
	It("loads, merges, and passes ansible-playbook options to ArgsWithLimit", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
options:
  force_handlers: true
  check: true
  forks: 10
  limit: webservers
  start_at_task: "Install packages"
  vault_ids:
    - "dev@/run/secrets/dev"
  tags:
    - deploy
    - config
  skip_tags:
    - slow
  extra_vars:
    - "env=prod"
  module_path:
    - "./library"
playbooks:
  - name: inherited
    playbook: site.yml
    inventory: inventory
  - name: overridden
    playbook: app.yml
    inventory: inventory
    options:
      force_handlers: false
      check: false
      forks: 20
      limit: dbservers
      start_at_task: "Start service"
      vault_ids:
        - "prod@/run/secrets/prod"
        - "shared@/run/secrets/shared"
      tags: []
      skip_tags:
        - debug
        - lint
      extra_vars:
        - "tier=db"
        - "@vars/db.yml"
      module_path:
        - "./custom_modules"
        - "./extra_modules"
`)).To(Succeed())

		proj, err := LoadProject(ProjectSpec{Name: "demo", Path: dir}, dir, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(proj.Playbooks).To(HaveLen(2))

		inherited := proj.Playbooks[0]
		Expect(inherited.Options.ForceHandlers).To(BeTrue())
		Expect(inherited.Options.Check).To(BeTrue())
		Expect(inherited.Options.Forks).To(Equal(10))
		Expect(inherited.Options.Limit).To(Equal("webservers"))
		Expect(inherited.Options.StartAtTask).To(Equal("Install packages"))
		Expect(inherited.Options.VaultIDs).To(Equal([]string{"dev@/run/secrets/dev"}))
		Expect(inherited.Options.Tags).To(Equal([]string{"deploy", "config"}))
		Expect(inherited.Options.SkipTags).To(Equal([]string{"slow"}))
		Expect(inherited.Options.ExtraVars).To(Equal([]string{"env=prod"}))
		Expect(inherited.Options.ModulePath).To(Equal([]string{"./library"}))

		Expect(inherited.ArgsWithLimit(false, "")).To(Equal([]string{
			"--diff", "-i", "inventory",
			"--check",
			"--limit", "webservers",
			"--connection", "strangsible_ssh",
			"--vault-id", "dev@/run/secrets/dev",
			"--force-handlers",
			"--forks", "10",
			"--start-at-task", "Install packages",
			"--tags", "deploy", "--tags", "config",
			"--skip-tags", "slow",
			"--extra-vars", "env=prod",
			"--module-path", "./library",
			"site.yml",
		}))

		// Runtime limit overrides configured options.limit.
		Expect(inherited.ArgsWithLimit(false, "web1")).To(ContainElements("--limit", "web1"))
		Expect(inherited.ArgsWithLimit(false, "web1")).NotTo(ContainElement("webservers"))

		overridden := proj.Playbooks[1]
		Expect(overridden.Options.ForceHandlers).To(BeFalse())
		Expect(overridden.Options.Check).To(BeFalse())
		Expect(overridden.Options.Forks).To(Equal(20))
		Expect(overridden.Options.Limit).To(Equal("dbservers"))
		Expect(overridden.Options.StartAtTask).To(Equal("Start service"))
		Expect(overridden.Options.VaultIDs).To(Equal([]string{"prod@/run/secrets/prod", "shared@/run/secrets/shared"}))
		Expect(overridden.Options.Tags).To(BeEmpty())
		Expect(overridden.Options.SkipTags).To(Equal([]string{"debug", "lint"}))
		Expect(overridden.Options.ExtraVars).To(Equal([]string{"tier=db", "@vars/db.yml"}))
		Expect(overridden.Options.ModulePath).To(Equal([]string{"./custom_modules", "./extra_modules"}))

		Expect(overridden.ArgsWithLimit(false, "")).To(Equal([]string{
			"--diff", "-i", "inventory",
			"--limit", "dbservers",
			"--connection", "strangsible_ssh",
			"--vault-id", "prod@/run/secrets/prod", "--vault-id", "shared@/run/secrets/shared",
			"--forks", "20",
			"--start-at-task", "Start service",
			"--skip-tags", "debug", "--skip-tags", "lint",
			"--extra-vars", "tier=db", "--extra-vars", "@vars/db.yml",
			"--module-path", "./custom_modules", "--module-path", "./extra_modules",
			"app.yml",
		}))
	})

	It("rejects non-positive forks", func() {
		dir := GinkgoT().TempDir()
		Expect(writeFile(filepath.Join(dir, ".strangsible.yml"), `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory
    options:
      forks: 0
`)).To(Succeed())

		_, err := LoadProject(ProjectSpec{Name: "demo", Path: dir}, dir, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("options.forks must be >= 1"))
	})

	It("defaults and validates server max_forks and job_timeout", func() {
		serverPath, projectPath, err := writeTree("", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		c, err := Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Server.MaxForks).To(Equal(DefaultMaxForks))
		Expect(c.Server.JobTimeout).To(Equal(DefaultJobTimeout))

		serverPath, projectPath, err = writeTree("max_forks: 50\njob_timeout: 45m\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		c, err = Load(serverPath, projectPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Server.MaxForks).To(Equal(50))
		Expect(c.Server.JobTimeout).To(Equal(45 * time.Minute))

		serverPath, projectPath, err = writeTree("max_forks: -1\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("max_forks"))

		serverPath, projectPath, err = writeTree("job_timeout: -5s\n", projectOne, strangsibleMinimal)
		Expect(err).NotTo(HaveOccurred())
		_, err = Load(serverPath, projectPath)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("job_timeout"))
	})
})

// Args builds the ansible-playbook argument list for this job. --diff is
// always included; an optional first argument enables check mode.
func (p PlaybookConfig) Args(check ...bool) []string {
	enabled := len(check) > 0 && check[0]
	return p.ArgsWithLimit(enabled, "")
}
