package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/jobmanager"
	"github.com/kakwa/strangsible/controller/jobqueue"
	"github.com/kakwa/strangsible/controller/project_manager"
	"github.com/kakwa/strangsible/controller/sandbox"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// TestMain lets the test binary serve as its own `worker` child process when
// serve integration tests spawn workers via os.Executable().
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		cmd := workerCmd()
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		cmd.SetArgs(os.Args[2:])
		if err := cmd.Execute(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestServer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Strangsible Server Suite")
}

// resetCLIGlobals resets the package-level cobra flag variables between specs.
func resetCLIGlobals() {
	serverConfigPath = ""
	projectConfigPath = ""
	socketPath = ""
	sandboxManifestPath = ""
	runtimeDir = ""
	workerID = -1
}

// writeLocalProject creates a minimal valid Ansible project directory with
// .strangsible.yml, playbook.yml and inventory.ini.
func writeLocalProject(t GinkgoTInterface, dir string) {
	t.Helper()
	Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(dir, ".strangsible.yml"), []byte(`playbooks:
  - name: site
    playbook: playbook.yml
    inventory: inventory.ini
`), 0o600)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(dir, "playbook.yml"), []byte(`- hosts: localhost
  gather_facts: false
  tasks:
    - name: noop
      ansible.builtin.debug:
        msg: ok
`), 0o600)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(dir, "inventory.ini"), []byte("localhost ansible_connection=local\n"), 0o600)).To(Succeed())
}

// writeGitOrigin creates a local git repository on branch main containing a
// valid .strangsible.yml, playbook.yml and inventory.ini.
func writeGitOrigin(t GinkgoTInterface) string {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "git-origin")
	repo, err := gogit.PlainInit(origin, false, gogit.WithDefaultBranch(plumbing.ReferenceName("refs/heads/main")))
	Expect(err).ToNot(HaveOccurred())
	writeLocalProject(t, origin)
	wt, err := repo.Worktree()
	Expect(err).ToNot(HaveOccurred())
	for _, f := range []string{".strangsible.yml", "playbook.yml", "inventory.ini"} {
		_, err = wt.Add(f)
		Expect(err).ToNot(HaveOccurred())
	}
	_, err = wt.Commit("initial", &gogit.CommitOptions{
		Author: &object.Signature{
			Name:  "strangsible-test",
			Email: "test@example.com",
			When:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	})
	Expect(err).ToNot(HaveOccurred())
	return origin
}

// reserveLocalAddr picks a free loopback TCP address for a test HTTP server.
func reserveLocalAddr(t GinkgoTInterface) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).ToNot(HaveOccurred())
	addr := ln.Addr().String()
	Expect(ln.Close()).To(Succeed())
	return addr
}

// shortTempDir creates a short directory under /tmp so unix socket paths stay
// well under the 108-byte sun_path limit.
func shortTempDir(t GinkgoTInterface, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestLocalServerURL checks the URL the worker's embedded lookup plugins use to
// reach this server's REST API, derived from the configured listen address.
func TestLocalServerURL(t *testing.T) {
	tests := []struct {
		name string
		srv  cfg.ServerConfig
		want string
	}{
		{
			name: "default wildcard listen",
			srv:  cfg.ServerConfig{ListenAddr: ":8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "explicit ipv4 wildcard",
			srv:  cfg.ServerConfig{ListenAddr: "0.0.0.0:9090"},
			want: "http://127.0.0.1:9090",
		},
		{
			name: "ipv6 wildcard",
			srv:  cfg.ServerConfig{ListenAddr: "[::]:8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "ipv6 loopback literal keeps brackets",
			srv:  cfg.ServerConfig{ListenAddr: "[::1]:8080"},
			want: "http://[::1]:8080",
		},
		{
			name: "explicit loopback",
			srv:  cfg.ServerConfig{ListenAddr: "127.0.0.1:8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "named host",
			srv:  cfg.ServerConfig{ListenAddr: "strangsible.internal:8443"},
			want: "http://strangsible.internal:8443",
		},
		{
			name: "tls switches scheme to https",
			srv: cfg.ServerConfig{
				ListenAddr: ":8443",
				TLS:        cfg.TLSConfig{Enabled: true},
			},
			want: "https://127.0.0.1:8443",
		},
		{
			name: "unparseable listen addr yields empty",
			srv:  cfg.ServerConfig{ListenAddr: "not-a-port"},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := localServerURL(tt.srv); got != tt.want {
				t.Errorf("localServerURL(%q) = %q, want %q", tt.srv.ListenAddr, got, tt.want)
			}
		})
	}
}

var _ = Describe("server CLI helpers", func() {
	BeforeEach(resetCLIGlobals)
	AfterEach(resetCLIGlobals)

	Describe("rootCmd, versionCmd and commandContext", func() {
		It("wires serve, user, worker and version subcommands and prints version", func() {
			cmd := rootCmd()
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			cmd.SetArgs([]string{"version"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(buf.String()).To(Equal(version.String() + "\n"))

			names := make([]string, 0, len(cmd.Commands()))
			for _, sub := range cmd.Commands() {
				names = append(names, sub.Name())
			}
			Expect(names).To(ContainElements("serve", "user", "worker", "version"))
			Expect(commandContext(nil)).To(Equal(context.Background()))
		})
	})

	Describe("serveCmd and workerCmd flag validation", func() {
		It("requires -s and -p on serve", func() {
			cmd := serveCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs(nil)
			Expect(cmd.Execute()).To(HaveOccurred())
		})

		It("returns an invalid configuration error from serve when config files do not exist", func() {
			cmd := serveCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			dir := GinkgoT().TempDir()
			cmd.SetArgs([]string{
				"-s", filepath.Join(dir, "missing-server.yml"),
				"-p", filepath.Join(dir, "missing-project.yml"),
			})
			Expect(cmd.Execute()).To(MatchError(ContainSubstring("invalid configuration")))
		})

		It("requires --socket, --worker-id, -s and -p on worker", func() {
			cmd := workerCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs(nil)
			Expect(cmd.Execute()).To(HaveOccurred())
		})
	})

	Describe("jobJitter", func() {
		dur := func(d time.Duration) *time.Duration { return &d }

		It("prefers playbook over project over server, honoring explicit zero", func() {
			Expect(jobJitter(dur(0), dur(time.Minute), dur(5*time.Minute))).To(Equal(time.Duration(0)))
			Expect(jobJitter(dur(10*time.Second), dur(time.Minute), dur(5*time.Minute))).To(Equal(10 * time.Second))
			Expect(jobJitter(nil, dur(2*time.Minute), dur(5*time.Minute))).To(Equal(2 * time.Minute))
			Expect(jobJitter(nil, nil, dur(5*time.Minute))).To(Equal(5 * time.Minute))
			Expect(jobJitter(nil, nil, nil)).To(Equal(time.Duration(0)))
		})
	})

	Describe("warnOn and logConfigWarnings", func() {
		It("logs warnings only when an error or warning entries are present", func() {
			core, logs := observer.New(zap.WarnLevel)
			lg := zap.New(core).Sugar()

			warnOn(lg, "ignored", nil)
			Expect(logs.Len()).To(Equal(0))

			warnOn(lg, "failed to stop", errors.New("boom"))
			Expect(logs.Len()).To(Equal(1))
			Expect(logs.All()[0].Message).To(Equal("failed to stop"))
			Expect(logs.All()[0].ContextMap()["error"]).To(Equal("boom"))

			logConfigWarnings(lg, nil)
			Expect(logs.Len()).To(Equal(1))

			logConfigWarnings(lg, []string{"warn one", "warn two"})
			Expect(logs.Len()).To(Equal(3))
			Expect(logs.All()[1].Message).To(Equal("configuration warning"))
			Expect(logs.All()[1].ContextMap()["warning"]).To(Equal("warn one"))
			Expect(logs.All()[2].ContextMap()["warning"]).To(Equal("warn two"))
		})
	})

	Describe("openEncryptedStore", func() {
		It("rejects invalid keys and opens an encrypted SQLite store with a valid key", func() {
			dsn := filepath.Join(GinkgoT().TempDir(), "enc.db")
			_, err := openEncryptedStore(context.Background(), dsn, "not-valid-base64!!!", zap.NewNop(), zap.NewNop())
			Expect(err).To(HaveOccurred())

			d, err := openEncryptedStore(context.Background(), dsn, testEncKey, zap.NewNop(), zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			defer func() { _ = d.Close() }()

			ctx := context.Background()
			Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "demo"}})).To(Succeed())
			pid, err := d.ProjectID(ctx, "demo")
			Expect(err).ToNot(HaveOccurred())
			Expect(d.AddSecret(ctx, store.SecretRecord{
				ProjectID: pid,
				Name:      "api_key",
				Values:    []string{"s3cret"},
			})).To(Succeed())
			sec, err := d.Secret(ctx, pid, "api_key")
			Expect(err).ToNot(HaveOccurred())
			Expect(sec.Values).To(Equal([]string{"s3cret"}))
		})
	})

	Describe("workerOptions", func() {
		It("returns only project pinning when sandboxing is disabled", func() {
			disabled := false
			conf := cfg.Config{Server: cfg.ServerConfig{Sandbox: cfg.SandboxConfig{Enabled: &disabled}}}
			projects := []cfg.ProjectConfig{{Name: "demo", Path: GinkgoT().TempDir()}}

			opts, err := workerOptions(conf, projects, zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			Expect(opts).To(HaveLen(1))
		})

		It("builds Landlock manifests when sandboxing is enabled and propagates DSN parse errors", func() {
			dir := GinkgoT().TempDir()
			serverConfigPath = filepath.Join(dir, "server.yml")
			projectConfigPath = filepath.Join(dir, "project.yml")
			projDir := filepath.Join(dir, "demo")
			writeLocalProject(GinkgoT(), projDir)

			enabled := true
			projects := []cfg.ProjectConfig{{Name: "demo", Path: projDir}}
			conf := cfg.Config{
				Server: cfg.ServerConfig{
					Database: cfg.DatabaseConfig{DSN: filepath.Join(dir, "strangsible.db")},
					Sandbox:  cfg.SandboxConfig{Enabled: &enabled},
				},
			}
			opts, err := workerOptions(conf, projects, zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			Expect(opts).To(HaveLen(2))

			// Malformed file: URI triggers a sandboxing.Build error.
			conf.Server.Database.DSN = "file://%zz"
			_, err = workerOptions(conf, projects, zap.NewNop())
			Expect(err).To(MatchError(ContainSubstring("build sandbox policies")))
		})
	})

	Describe("scheduleCallbacks", func() {
		It("lists jobs with inherited jitter, triggers runs, skips in-flight runs and skips SSH backoff", func() {
			ctx := context.Background()
			dir := GinkgoT().TempDir()
			st := openUserStore(GinkgoT(), filepath.Join(dir, "sched.db"))

			pbJitter := 15 * time.Second
			projJitter := 2 * time.Minute
			srvJitter := 5 * time.Minute
			projects := []cfg.ProjectConfig{
				{
					Name:           "home",
					Path:           dir,
					ScheduleJitter: &projJitter,
					Playbooks: []cfg.PlaybookConfig{
						{Name: "site", Schedule: "@every 5m", ScheduleJitter: &pbJitter, Inventory: "inventory.ini"},
						{Name: "backup", Schedule: "@every 1h", Inventory: "inventory.ini"},
					},
				},
				{
					Name: "edge",
					Path: dir,
					Playbooks: []cfg.PlaybookConfig{
						{Name: "apply", Schedule: "@every 10m", Inventory: "inventory.ini"},
					},
				},
			}
			Expect(st.SyncProjects(ctx, projects)).To(Succeed())

			projectMgr := project_manager.New(projects, zap.NewNop(), st, st)

			// Queue 1 (not started): first enqueue marks home/site in flight;
			// second scheduled trigger sees ErrRunInFlight and skips cleanly.
			q1, err := jobqueue.Open(ctx, filepath.Join(dir, "q1.db"), 1, nil, zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			defer q1.Close()

			provider, runScheduled := scheduleCallbacks(projectMgr, st, q1, &srvJitter, zap.NewNop())
			jobs := provider()
			Expect(jobs).To(ConsistOf(
				jobqueue.Job{Project: "home", Playbook: "site", Schedule: "@every 5m", Jitter: 15 * time.Second},
				jobqueue.Job{Project: "home", Playbook: "backup", Schedule: "@every 1h", Jitter: 2 * time.Minute},
				jobqueue.Job{Project: "edge", Playbook: "apply", Schedule: "@every 10m", Jitter: 5 * time.Minute},
			))

			Expect(runScheduled(ctx, "home", "site")).To(Succeed())
			runs, err := st.ListRuns(ctx, 10)
			Expect(err).ToNot(HaveOccurred())
			Expect(runs).To(HaveLen(1))

			// While home/site is already in flight, a second scheduled tick is skipped with nil error.
			Expect(runScheduled(ctx, "home", "site")).To(Succeed())
			runs, err = st.ListRuns(ctx, 10)
			Expect(err).ToNot(HaveOccurred())
			Expect(runs).To(HaveLen(1))

			// Unknown project/playbook returns an error.
			Expect(runScheduled(ctx, "missing", "site")).To(HaveOccurred())

			// Queue 2 (started with a handler returning ErrSSHConnection): triggers
			// SSH backoff so runScheduled skips without creating another run.
			q2, err := jobqueue.Open(ctx, filepath.Join(dir, "q2.db"), 1,
				func(context.Context, string, string, uuid.UUID, bool) error {
					return fmt.Errorf("dial: %w", ansible_playbook_wrapper.ErrSSHConnection)
				}, zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			defer q2.Close()
			Expect(q2.Start(ctx)).To(Succeed())

			_, runScheduled2 := scheduleCallbacks(projectMgr, st, q2, &srvJitter, zap.NewNop())
			Expect(runScheduled2(ctx, "edge", "apply")).To(Succeed())
			Eventually(func() bool {
				return q2.ScheduledRunAllowed("edge", "apply")
			}, "10s", "50ms").Should(BeFalse())

			beforeRuns, err := st.ListRuns(ctx, 10)
			Expect(err).ToNot(HaveOccurred())
			Expect(runScheduled2(ctx, "edge", "apply")).To(Succeed())
			afterRuns, err := st.ListRuns(ctx, 10)
			Expect(err).ToNot(HaveOccurred())
			Expect(afterRuns).To(HaveLen(len(beforeRuns)))

			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			Expect(q2.Stop(stopCtx)).To(Succeed())
		})
	})

	Describe("runWorker", func() {
		It("validates required inputs, sandbox manifests and configuration", func() {
			// Empty socket path.
			Expect(runWorker(nil, nil)).To(MatchError("--socket is required"))

			// Negative worker ID.
			socketPath = filepath.Join(GinkgoT().TempDir(), "w.sock")
			workerID = -1
			Expect(runWorker(nil, nil)).To(MatchError("--worker-id is required and must be non-negative"))

			// Missing sandbox manifest file.
			workerID = 0
			sandboxManifestPath = filepath.Join(GinkgoT().TempDir(), "missing-manifest.json")
			Expect(runWorker(nil, nil)).To(HaveOccurred())

			// Invalid configuration files.
			sandboxManifestPath = ""
			serverConfigPath = filepath.Join(GinkgoT().TempDir(), "missing-server.yml")
			projectConfigPath = filepath.Join(GinkgoT().TempDir(), "missing-project.yml")
			Expect(runWorker(nil, nil)).To(MatchError(ContainSubstring("invalid configuration")))

			// Sandbox manifest referencing a project not in project.yml.
			dir := GinkgoT().TempDir()
			projDir := filepath.Join(dir, "demo")
			writeLocalProject(GinkgoT(), projDir)
			serverConfigPath = writeServerConfig(GinkgoT(), filepath.Join(dir, "w.db"))
			projectConfigPath = filepath.Join(dir, "project.yml")
			Expect(os.WriteFile(projectConfigPath, []byte(fmt.Sprintf("projects:\n  - name: demo\n    path: %q\n", projDir)), 0o600)).To(Succeed())

			manifestPath := filepath.Join(dir, "manifest.json")
			Expect((sandboxing.Manifest{Project: "unknown-project"}).WriteFile(manifestPath)).To(Succeed())
			sandboxManifestPath = manifestPath
			Expect(runWorker(nil, nil)).To(MatchError(`sandbox manifest names unknown project "unknown-project"`))
		})

		It("starts a live worker over a unix socket, answers Ping, and stops cleanly on context cancel", func() {
			dir := shortTempDir(GinkgoT(), "st-wrk-")
			projDir := filepath.Join(dir, "demo")
			writeLocalProject(GinkgoT(), projDir)

			srvPath := filepath.Join(dir, "server.yml")
			Expect(os.WriteFile(srvPath, []byte(fmt.Sprintf(
				"listen_addr: \"127.0.0.1:9123\"\ndatabase:\n  dsn: %q\nencryption:\n  key: %s\nsandbox:\n  enabled: false\n",
				filepath.Join(dir, "worker.db"), testEncKey,
			)), 0o600)).To(Succeed())
			projPath := filepath.Join(dir, "project.yml")
			Expect(os.WriteFile(projPath, []byte(fmt.Sprintf("projects:\n  - name: demo\n    path: %q\n", projDir)), 0o600)).To(Succeed())

			sockPath := filepath.Join(dir, "w.sock")
			rtDir := filepath.Join(dir, "rt")
			Expect(os.MkdirAll(rtDir, 0o700)).To(Succeed())

			origLocalURL, hadLocalURL := os.LookupEnv("STRANGSIBLE_LOCAL_URL")
			DeferCleanup(func() {
				if hadLocalURL {
					_ = os.Setenv("STRANGSIBLE_LOCAL_URL", origLocalURL)
				} else {
					_ = os.Unsetenv("STRANGSIBLE_LOCAL_URL")
				}
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			cmd := workerCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{
				"--socket", sockPath,
				"--worker-id", "0",
				"-s", srvPath,
				"-p", projPath,
				"--runtime-dir", rtDir,
			})

			done := make(chan error, 1)
			go func() {
				done <- cmd.ExecuteContext(ctx)
			}()
			stopped := false
			DeferCleanup(func() {
				cancel()
				if !stopped {
					Eventually(done, "15s", "50ms").Should(Receive())
				}
			})

			dialCtx, dialCancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer dialCancel()
			cli, err := jobmanager.Dial(dialCtx, sockPath)
			Expect(err).ToNot(HaveOccurred())

			pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer pingCancel()
			Expect(cli.Ping(pingCtx)).To(Succeed())

			// Dispatching a run with an unknown SSH scope exercises the worker's
			// on-demand project refresh callback without invoking Ansible.
			_, err = cli.RunPlaybook(pingCtx, "demo", "demo/unknown-scope", projDir, false)
			Expect(err).To(HaveOccurred())
			Expect(cli.Close()).To(Succeed())

			Expect(os.Getenv("STRANGSIBLE_LOCAL_URL")).To(Equal("http://127.0.0.1:9123"))

			cancel()
			Eventually(done, "15s", "50ms").Should(Receive(BeNil()))
			stopped = true
		})
	})

	Describe("serve (run and shutdown)", func() {
		It("cleans up opened resources when worker startup fails", func() {
			dir := GinkgoT().TempDir()
			projDir := filepath.Join(dir, "demo")
			writeLocalProject(GinkgoT(), projDir)

			// Point workdir at a regular file so jobmanager.NewManager fails
			// immediately inside MkdirAll, exercising run()'s fail() cleanup.
			blocker := filepath.Join(dir, "not-a-dir")
			Expect(os.WriteFile(blocker, []byte("x"), 0o600)).To(Succeed())

			srvPath := filepath.Join(dir, "server.yml")
			Expect(os.WriteFile(srvPath, []byte(fmt.Sprintf(
				"database:\n  dsn: %q\nencryption:\n  key: %s\nworkdir: %q\nsandbox:\n  enabled: false\n",
				filepath.Join(dir, "fail.db"), testEncKey, blocker,
			)), 0o600)).To(Succeed())
			projPath := filepath.Join(dir, "project.yml")
			Expect(os.WriteFile(projPath, []byte(fmt.Sprintf("projects:\n  - name: demo\n    path: %q\n", projDir)), 0o600)).To(Succeed())

			cmd := serveCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"-s", srvPath, "-p", projPath})
			Expect(cmd.Execute()).To(MatchError(ContainSubstring("failed to start workers")))
		})

		It("handles a non-git project and shuts down cleanly when ListenAndServe fails", func() {
			dir := shortTempDir(GinkgoT(), "st-bind-")
			projDir := filepath.Join(dir, "demo")
			writeLocalProject(GinkgoT(), projDir)

			// Hold a loopback port open so ListenAndServe immediately fails with
			// address already in use, exercising the non-git branch and shutdown.
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			Expect(err).ToNot(HaveOccurred())
			defer func() { _ = ln.Close() }()

			srvPath := filepath.Join(dir, "server.yml")
			Expect(os.WriteFile(srvPath, []byte(fmt.Sprintf(
				"listen_addr: %q\nlog_level: warn\nriver_logs:\n  level: error\nworkers: 1\nworkdir: %q\ndatabase:\n  dsn: %q\nencryption:\n  key: %s\nsandbox:\n  enabled: false\nauth_disable: true\n",
				ln.Addr().String(), filepath.Join(dir, "wd"), filepath.Join(dir, "bind.db"), testEncKey,
			)), 0o600)).To(Succeed())
			projPath := filepath.Join(dir, "project.yml")
			Expect(os.WriteFile(projPath, []byte(fmt.Sprintf("projects:\n  - name: demo\n    path: %q\n", projDir)), 0o600)).To(Succeed())

			cmd := serveCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"-s", srvPath, "-p", projPath})
			Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		})

		It("boots the master with workers, git sync, auth backends, HTTP API and shuts down cleanly on context cancel", func() {
			dir := shortTempDir(GinkgoT(), "st-srv-")
			localProjDir := filepath.Join(dir, "local-proj")
			writeLocalProject(GinkgoT(), localProjDir)
			gitOrigin := writeGitOrigin(GinkgoT())
			gitCheckout := filepath.Join(dir, "git-proj")

			addr := reserveLocalAddr(GinkgoT())
			var dbDSN string
			var housekeepingYAML string
			if os.Getenv("STRANGSIBLE_TEST_DSN") != "" {
				dbDSN = testutil.TestDSN(GinkgoT(), "serve")
				housekeepingYAML = `retention:
  interval: 1h
  max_age: 24h
  max_count: 100
host_cleanup:
  interval: 1h
  delay: 24h
`
			} else {
				dbDSN = filepath.Join(dir, "server.db")
			}
			workdir := filepath.Join(dir, "wd")

			srvPath := filepath.Join(dir, "server.yml")
			Expect(os.WriteFile(srvPath, []byte(fmt.Sprintf(`listen_addr: %q
log_level: warn
river_logs:
  level: error
database_logs:
  level: warn
schedule: "@every 1h"
workers: 1
workdir: %q
database:
  dsn: %q
encryption:
  key: %s
sandbox:
  enabled: false
%sauth:
  local:
    enabled: true
  roles:
    default: viewer
    groups:
      admins: admin
  ldap:
    enabled: true
    url: ldap://127.0.0.1:1389
    base_dn: dc=example,dc=com
  oauth2:
    enabled: true
    client_id: test-client
    client_secret: test-secret
    auth_url: http://127.0.0.1:19999/auth
    token_url: http://127.0.0.1:19999/token
    user_info_url: http://127.0.0.1:19999/userinfo
    redirect_url: http://127.0.0.1:8080/api/v1/login/oauth2/callback
`, addr, workdir, dbDSN, testEncKey, housekeepingYAML)), 0o600)).To(Succeed())

			// Provision a local admin account through the user CLI before booting serve.
			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", srvPath, "--password-stdin", "--role", "admin", "admin"},
				"admin-pass\n", nil)
			Expect(err).ToNot(HaveOccurred())

			projPath := filepath.Join(dir, "project.yml")
			Expect(os.WriteFile(projPath, []byte(fmt.Sprintf(`projects:
  - name: local-demo
    path: %q
    roles:
      ops: user
  - name: git-demo
    path: %q
    git:
      url: %q
      branch: main
      sync_interval: 200ms
`, localProjDir, gitCheckout, gitOrigin)), 0o600)).To(Succeed())

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			cmd := serveCmd()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"-s", srvPath, "-p", projPath})

			done := make(chan error, 1)
			go func() {
				done <- cmd.ExecuteContext(ctx)
			}()
			stopped := false
			DeferCleanup(func() {
				cancel()
				if !stopped {
					Eventually(done, "20s", "50ms").Should(Receive())
				}
			})

			httpClient := &http.Client{Timeout: 2 * time.Second}
			baseURL := "http://" + addr

			// Wait until the server is up and the initial git project sync has completed.
			Eventually(func() string {
				select {
				case err := <-done:
					stopped = true
					Fail(fmt.Sprintf("serve exited early: %v", err))
				default:
				}
				resp, err := httpClient.Get(baseURL + "/api/v1/health")
				if err != nil {
					return ""
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					return ""
				}
				var body struct {
					Status string `json:"status"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
					return ""
				}
				return body.Status
			}, "30s", "100ms").Should(Equal("ok"))

			// Verify configured authentication backends are exposed by the live API.
			resp, err := httpClient.Get(baseURL + "/api/v1/login/methods")
			Expect(err).ToNot(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var methods struct {
				Methods []string `json:"methods"`
			}
			Expect(json.NewDecoder(resp.Body).Decode(&methods)).To(Succeed())
			Expect(methods.Methods).To(ConsistOf("local", "ldap", "oauth2"))

			// Log in with the user provisioned via `user add` and verify the synced projects.
			loginResp, err := httpClient.Post(baseURL+"/api/v1/login", "application/json",
				strings.NewReader(`{"username":"admin","password":"admin-pass"}`))
			Expect(err).ToNot(HaveOccurred())
			defer loginResp.Body.Close()
			Expect(loginResp.StatusCode).To(Equal(http.StatusOK))
			var sessionCookie *http.Cookie
			for _, c := range loginResp.Cookies() {
				if c.Value != "" {
					sessionCookie = c
					break
				}
			}
			Expect(sessionCookie).ToNot(BeNil())

			// Push a new playbook commit to the git origin and wait for the periodic
			// git sync housekeeping loop to refresh the database and applier.
			repo, err := gogit.PlainOpen(gitOrigin)
			Expect(err).ToNot(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(gitOrigin, ".strangsible.yml"), []byte(`playbooks:
  - name: site
    playbook: playbook.yml
    inventory: inventory.ini
  - name: extra
    playbook: playbook.yml
    inventory: inventory.ini
`), 0o600)).To(Succeed())
			wt, err := repo.Worktree()
			Expect(err).ToNot(HaveOccurred())
			_, err = wt.Add(".strangsible.yml")
			Expect(err).ToNot(HaveOccurred())
			_, err = wt.Commit("add extra playbook", &gogit.CommitOptions{
				Author: &object.Signature{
					Name:  "strangsible-test",
					Email: "test@example.com",
					When:  time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
				},
			})
			Expect(err).ToNot(HaveOccurred())

			Eventually(func() []string {
				req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/projects/git-demo/playbooks", nil)
				if err != nil {
					return nil
				}
				req.AddCookie(sessionCookie)
				r, err := httpClient.Do(req)
				if err != nil {
					return nil
				}
				defer r.Body.Close()
				if r.StatusCode != http.StatusOK {
					return nil
				}
				var page struct {
					Data []struct {
						Name string `json:"name"`
					} `json:"data"`
				}
				if err := json.NewDecoder(r.Body).Decode(&page); err != nil {
					return nil
				}
				names := make([]string, 0, len(page.Data))
				for _, item := range page.Data {
					names = append(names, item.Name)
				}
				return names
			}, "10s", "100ms").Should(ConsistOf("site", "extra"))

			// Trigger graceful shutdown via context cancellation.
			cancel()
			Eventually(done, "20s", "50ms").Should(Receive(BeNil()))
			stopped = true
		})
	})
})
