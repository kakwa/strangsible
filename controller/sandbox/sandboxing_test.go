package sandboxing

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSandboxing(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Sandboxing Suite")
}

const (
	helperManifestEnv  = "STRANGSIBLE_SANDBOX_TEST_MANIFEST"
	helperProjectEnv   = "STRANGSIBLE_SANDBOX_TEST_COLLECTION"
	helperNeighborEnv  = "STRANGSIBLE_SANDBOX_TEST_NEIGHBOR"
	helperScratchEnv   = "STRANGSIBLE_SANDBOX_TEST_SCRATCH"
	helperAllowedEnv   = "STRANGSIBLE_SANDBOX_TEST_EXEC_ALLOWED"
	helperForbiddenEnv = "STRANGSIBLE_SANDBOX_TEST_EXEC_FORBIDDEN"
)

// TestSandboxHelperProcess is run as a child process by the Landlock isolation
// spec. Applying Landlock is irreversible, so the checks live in a subprocess.
// It must stay a plain Go test: the isolation spec re-runs the test binary
// with -test.run=^TestSandboxHelperProcess$ and reads its stdout as the
// verdict.
func TestSandboxHelperProcess(t *testing.T) {
	manifestPath := os.Getenv(helperManifestEnv)
	if manifestPath == "" {
		return
	}
	m, err := ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(m); err != nil {
		t.Fatal(err)
	}

	project := os.Getenv(helperProjectEnv)
	neighbor := os.Getenv(helperNeighborEnv)
	scratch := os.Getenv(helperScratchEnv)

	if _, err := os.ReadFile(filepath.Join(project, "own.txt")); err != nil {
		fmt.Println("cannot read own project:", err)
		return
	}
	if _, err := os.ReadFile(neighbor); err == nil {
		fmt.Println("can read another project's secret")
		return
	}
	if err := os.WriteFile(filepath.Join(project, "new.txt"), []byte("x"), 0o600); err == nil {
		fmt.Println("can write to the project")
		return
	}
	if err := os.WriteFile(filepath.Join(scratch, "new.txt"), []byte("x"), 0o600); err != nil {
		fmt.Println("cannot write to scratch:", err)
		return
	}
	// Execution: an allow-listed binary must run (its exit status may be
	// non-zero, but it must not be denied), and a binary outside the allow
	// list must be denied by Landlock.
	if allowed := os.Getenv(helperAllowedEnv); allowed != "" {
		cmd := exec.Command(allowed)
		cmd.Stdin = strings.NewReader("") // do not let exec open /dev/null
		if err := cmd.Run(); err != nil && isPermissionDenied(err) {
			fmt.Println("allowed binary denied:", err)
			return
		}
	}
	if forbidden := os.Getenv(helperForbiddenEnv); forbidden != "" {
		cmd := exec.Command(forbidden)
		cmd.Stdin = strings.NewReader("")
		if err := cmd.Run(); !isPermissionDenied(err) {
			fmt.Println("non-allow-listed binary executable:", err)
			return
		}
	}
	fmt.Println("ok")
	// Avoid the test harness's PASS line; the parent compares exact output.
	os.Exit(0)
}

// isPermissionDenied reports whether err carries a kernel access denial.
// Landlock denials surface as EACCES ("permission denied"); older kernels or
// other LSMs may report EPERM ("operation not permitted").
func isPermissionDenied(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "permission denied") || strings.Contains(msg, "operation not permitted")
}

var _ = Describe("Landlock isolation", func() {
	It("confines a worker to its own project and denies cross-project access", func() {
		if !KernelSupported() {
			Skip("kernel does not support Landlock")
		}
		root := GinkgoT().TempDir()
		project := filepath.Join(root, "project")
		neighborDir := filepath.Join(root, "neighbor")
		scratch := filepath.Join(root, "scratch")
		for _, dir := range []string{project, neighborDir, scratch} {
			Expect(os.MkdirAll(dir, 0o700)).ToNot(HaveOccurred())
		}
		neighbor := filepath.Join(neighborDir, "secret.txt")
		for path, data := range map[string]string{
			filepath.Join(project, "own.txt"): "mine",
			neighbor:                          "theirs",
		} {
			Expect(os.WriteFile(path, []byte(data), 0o600)).ToNot(HaveOccurred())
		}

		server := filepath.Join(root, "server.yml")
		projectCfg := filepath.Join(root, "project.yml")
		for _, p := range []string{server, projectCfg} {
			Expect(os.WriteFile(p, []byte(""), 0o600)).ToNot(HaveOccurred())
		}
		// The zero-value config is enabled: sandboxing is on unless
		// explicitly turned off.
		manifests, err := Build(cfg.SandboxConfig{}, []cfg.ProjectConfig{{
			Name: "test", Path: project, WorkingDir: project,
		}}, server, projectCfg, "")
		Expect(err).ToNot(HaveOccurred())
		m := manifests["test"]
		m.Rules = append(m.Rules, Rule{Path: scratch, Mode: ModeRW, Kind: KindDir, Refer: true, ResolveUnix: true})
		mPath := filepath.Join(root, "manifest.json")
		Expect(m.WriteFile(mPath)).ToNot(HaveOccurred())

		// Pick an allow-listed binary (first existing exec rule) and a binary
		// that exists but is not allow-listed (for the exec-denied check).
		allowed, forbidden := "", ""
		for _, r := range m.Rules {
			if r.Mode == ModeExec {
				if _, err := os.Stat(r.Path); err == nil {
					allowed = r.Path
					break
				}
			}
		}
		allowSet := map[string]bool{}
		for _, r := range m.Rules {
			if r.Mode == ModeExec {
				allowSet[r.Path] = true
				if resolved, err := filepath.EvalSymlinks(r.Path); err == nil {
					allowSet[resolved] = true
				}
			}
		}
		for _, c := range []string{"/usr/bin/ls", "/bin/ls", "/usr/bin/find", "/bin/find"} {
			if _, err := os.Stat(c); err != nil {
				continue
			}
			resolved := c
			if r, err := filepath.EvalSymlinks(c); err == nil {
				resolved = r
			}
			if !allowSet[c] && !allowSet[resolved] {
				forbidden = c
				break
			}
		}

		cmd := exec.Command(os.Args[0], "-test.run=^TestSandboxHelperProcess$")
		cmd.Env = append(os.Environ(),
			helperManifestEnv+"="+mPath,
			helperProjectEnv+"="+project,
			helperNeighborEnv+"="+neighbor,
			helperScratchEnv+"="+scratch,
			helperAllowedEnv+"="+allowed,
			helperForbiddenEnv+"="+forbidden,
		)
		// Only the helper's stdout carries the verdict: it prints exactly one of
		// the "cannot ..."/"can ..."/"ok" lines above. Under -cover the re-run
		// test binary also tries to emit coverage files to GOCOVERDIR on exit,
		// which Landlock rightly denies; that noise goes to stderr and must not
		// affect the comparison.
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
		Expect(err).ToNot(HaveOccurred(),
			"sandbox helper failed\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
	})
})

var _ = Describe("Build", func() {
	It("marks certificate and secret material read-only", func() {
		root := GinkgoT().TempDir()
		secrets := filepath.Join(root, "secrets")
		Expect(os.MkdirAll(secrets, 0o700)).ToNot(HaveOccurred())
		paths := map[string]string{
			"key":         filepath.Join(secrets, "id_ed25519"),
			"ca":          filepath.Join(secrets, "ssh_ca_key"),
			"role":        filepath.Join(secrets, "role_id"),
			"secret":      filepath.Join(secrets, "secret_id"),
			"vault-ca":    filepath.Join(secrets, "vault-ca.pem"),
			"known_hosts": filepath.Join(secrets, "known_hosts"),
			"host_ca":     filepath.Join(secrets, "host_ca.pem"),
		}
		for _, p := range paths {
			Expect(os.WriteFile(p, []byte("secret"), 0o600)).ToNot(HaveOccurred())
		}
		project := cfg.ProjectConfig{
			Name: "home", Path: filepath.Join(root, "project"), WorkingDir: filepath.Join(root, "project"),
			SSHKeys: []cfg.SSHKeySpec{{
				Name:           "deploy",
				PrivateKeyFile: paths["key"],
			}},
			UserCAs: []cfg.SSHCertificateSpec{
				{
					Name:     "internal",
					Backend:  cfg.CertificateInternal,
					Internal: &cfg.SSHCertInternalSpec{CAKeyFile: paths["ca"]},
				},
				{
					Name:    "vault",
					Backend: cfg.CertificateVault,
					Vault: &cfg.SSHCertVaultSpec{
						Addr:         "https://vault.example",
						Role:         "ssh",
						RoleIDFile:   paths["role"],
						SecretIDFile: paths["secret"],
						CACertFile:   paths["vault-ca"],
					},
				},
			},
			HostCAs: []cfg.SSHHostKeySpec{{
				Name:           "corp",
				KnownHostsFile: paths["known_hosts"],
				CAFiles:        []string{paths["host_ca"]},
			}},
		}
		manifests, err := Build(cfg.SandboxConfig{}, []cfg.ProjectConfig{project},
			filepath.Join(root, "server.yml"), filepath.Join(root, "project.yml"), "")
		Expect(err).ToNot(HaveOccurred())
		modes := map[string]string{}
		for _, r := range manifests["home"].Rules {
			modes[r.Path] = r.Mode
		}
		for _, p := range paths {
			Expect(modes[p]).To(Equal(ModeRO))
		}
	})

	It("keeps the project read-only even when it is listed as writable", func() {
		root := GinkgoT().TempDir()
		projectDir := filepath.Join(root, "project")
		Expect(os.MkdirAll(projectDir, 0o700)).ToNot(HaveOccurred())
		keyFile := filepath.Join(projectDir, "site.auto.json")
		project := cfg.ProjectConfig{
			Name: "home", Path: projectDir, WorkingDir: projectDir,
			Playbooks: []cfg.PlaybookConfig{{
				Name: "site",
				Options: cfg.PlaybookOptions{SSH: cfg.SSHConfig{
					Enabled: true,
				}},
			}},
		}
		manifests, err := Build(cfg.SandboxConfig{
			WriteAllow: []string{projectDir},
		}, []cfg.ProjectConfig{project}, filepath.Join(root, "server.yml"), filepath.Join(root, "project.yml"), "")
		Expect(err).ToNot(HaveOccurred())
		m := manifests["home"]

		_, err = os.Stat(keyFile)
		Expect(os.IsNotExist(err)).To(BeTrue(), "legacy host-key file exists or stat failed: %v", err)
		for _, r := range m.Rules {
			if r.Path == projectDir {
				Expect(r.Mode).To(Equal(ModeRO))
				continue
			}
			Expect(r.Mode == ModeRW && strings.HasPrefix(r.Path, projectDir+string(filepath.Separator))).
				To(BeFalse(), "unexpected writable path inside project: %q", r.Path)
		}
	})

	It("makes a local SQLite database writable", func() {
		root := GinkgoT().TempDir()
		dbDir := filepath.Join(root, "data")
		Expect(os.MkdirAll(dbDir, 0o700)).ToNot(HaveOccurred())
		dbFile := filepath.Join(dbDir, "strangsible.db")
		Expect(os.WriteFile(dbFile, []byte("sqlite"), 0o600)).ToNot(HaveOccurred())
		project := cfg.ProjectConfig{
			Name: "home", Path: filepath.Join(root, "project"), WorkingDir: filepath.Join(root, "project"),
		}
		build := func(t GinkgoTInterface, dsn string) map[string]Rule {
			manifests, err := Build(cfg.SandboxConfig{}, []cfg.ProjectConfig{project},
				filepath.Join(root, "server.yml"), filepath.Join(root, "project.yml"), dsn)
			if err != nil {
				t.Fatalf("dsn %q: %v", dsn, err)
			}
			rules := map[string]Rule{}
			for _, r := range manifests["home"].Rules {
				rules[r.Path] = r
			}
			return rules
		}
		// Every shape the store opens must yield read/write rules for the file
		// and its directory (the journal and WAL files live there).
		for _, dsn := range []string{
			dbFile,
			"file:" + dbFile,
			"file:" + dbFile + "?_pragma=foreign_keys(1)",
			"file:" + dbFile + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate",
			"sqlite://" + dbFile,
			"sqlite3://" + dbFile,
		} {
			rules := build(GinkgoT(), dsn)
			file, ok := rules[dbFile]
			Expect(ok).To(BeTrue(), "dsn %q: db file rule present", dsn)
			Expect(file.Mode).To(Equal(ModeRW), "dsn %q: db file rule = %+v", dsn, file)
			Expect(file.Kind).To(Equal(KindFile), "dsn %q: db file rule = %+v", dsn, file)
			dir, ok := rules[dbDir]
			Expect(ok).To(BeTrue(), "dsn %q: db dir rule present", dsn)
			Expect(dir.Mode).To(Equal(ModeRW), "dsn %q: db dir rule = %+v", dsn, dir)
			Expect(dir.Kind).To(Equal(KindDir), "dsn %q: db dir rule = %+v", dsn, dir)
		}
		// A relative path resolves against the process working directory, the
		// same one the worker inherits.
		GinkgoT().Chdir(root)
		rules := build(GinkgoT(), "data/strangsible.db")
		Expect(rules[dbFile].Mode).To(Equal(ModeRW))
		Expect(rules[dbFile].Kind).To(Equal(KindFile))
		// A database that does not exist yet still gets rules, marked
		// ignore-missing so a worker can apply the sandbox before the file is
		// created and rely on the directory rule to create it.
		missing := filepath.Join(dbDir, "fresh.db")
		rules = build(GinkgoT(), missing)
		file := rules[missing]
		Expect(file.Mode).To(Equal(ModeRW), "missing db file: rule = %+v", file)
		Expect(file.IgnoreMissing).To(BeTrue(), "missing db file: rule = %+v", file)
		dir := rules[dbDir]
		Expect(dir.Mode).To(Equal(ModeRW), "missing db dir: rule = %+v", dir)
		Expect(dir.IgnoreMissing).To(BeTrue(), "missing db dir: rule = %+v", dir)
		// A PostgreSQL DSN addresses a server, not a file: no database rules.
		rules = build(GinkgoT(), "postgres://user:pass@localhost:5432/strangsible")
		for _, p := range []string{dbFile, dbDir} {
			Expect(rules[p].Mode).To(BeEmpty(), "postgres dsn: unexpected rule for %q: %+v", p, rules[p])
		}
	})

	It("makes read_allow entries read-only", func() {
		projectDir := GinkgoT().TempDir()
		project := cfg.ProjectConfig{
			Name: "home", Path: projectDir, WorkingDir: projectDir,
		}
		manifests, err := Build(cfg.SandboxConfig{
			ReadAllow: []string{"/etc/machine-id", "/etc/ssl/certs"},
		}, []cfg.ProjectConfig{project}, filepath.Join(GinkgoT().TempDir(), "server.yml"), filepath.Join(GinkgoT().TempDir(), "project.yml"), "")
		Expect(err).ToNot(HaveOccurred())
		modes := map[string]string{}
		for _, r := range manifests["home"].Rules {
			modes[r.Path] = r.Mode
		}
		// Configured readable paths are granted read-only, even when they
		// do not exist (the rules are marked ignore-missing).
		for _, p := range []string{"/etc/machine-id", "/etc/ssl/certs"} {
			Expect(modes[p]).To(Equal(ModeRO), "rule for %q", p)
		}
	})
})

var _ = Describe("defaults", func() {
	It("never allows sudo, rm or chmod to execute", func() {
		for _, p := range defaultExecPaths() {
			Expect([]string{
				"/usr/bin/sudo", "/bin/sudo",
				"/usr/bin/rm", "/bin/rm",
				"/usr/bin/chmod", "/bin/chmod",
			}).NotTo(ContainElement(p), "default exec set contains %q", p)
		}
	})

	It("never allows reading /etc/sudoers", func() {
		for _, p := range defaultReadPaths() {
			Expect(p).NotTo(HavePrefix("/etc/sudoers"), "default read set contains %q", p)
		}
	})
})
