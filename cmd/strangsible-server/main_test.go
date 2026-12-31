package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/google/uuid"
	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/controller/projects"
	"github.com/kakwa/strangsible/controller/queue"
	"github.com/kakwa/strangsible/controller/worker/pool"
	"github.com/kakwa/strangsible/controller/worker/sandbox"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/sys/unix"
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

var _ = Describe("localServerURL", func() {
	DescribeTable("derives the worker loopback API URL from the listen address",
		func(srv cfg.ServerConfig, want string) {
			Expect(localServerURL(srv)).To(Equal(want))
		},
		Entry("default wildcard listen", cfg.ServerConfig{ListenAddr: ":8080"}, "http://127.0.0.1:8080"),
		Entry("explicit ipv4 wildcard", cfg.ServerConfig{ListenAddr: "0.0.0.0:9090"}, "http://127.0.0.1:9090"),
		Entry("ipv6 wildcard", cfg.ServerConfig{ListenAddr: "[::]:8080"}, "http://127.0.0.1:8080"),
		Entry("ipv6 loopback literal keeps brackets", cfg.ServerConfig{ListenAddr: "[::1]:8080"}, "http://[::1]:8080"),
		Entry("explicit loopback", cfg.ServerConfig{ListenAddr: "127.0.0.1:8080"}, "http://127.0.0.1:8080"),
		Entry("named host", cfg.ServerConfig{ListenAddr: "strangsible.internal:8443"}, "http://strangsible.internal:8443"),
		Entry("tls switches scheme to https", cfg.ServerConfig{ListenAddr: ":8443", TLS: cfg.TLSConfig{Enabled: true}}, "https://127.0.0.1:8443"),
		Entry("unparseable listen addr yields empty", cfg.ServerConfig{ListenAddr: "not-a-port"}, ""),
	)
})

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
			Expect(names).To(ContainElements("serve", "user", "webhook-key", "worker", "version"))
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

			// Malformed file: URI triggers a sandbox.Build error.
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
			projs := []cfg.ProjectConfig{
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
			Expect(st.SyncProjects(ctx, projs)).To(Succeed())

			projectMgr := projects.New(projs, zap.NewNop(), st, st)

			// scheduleJobProvider resolves jitter inheritance: playbook > project > server.
			provider := scheduleJobProvider(projectMgr, &srvJitter)
			jobs := provider()
			Expect(jobs).To(ConsistOf(
				queue.Job{Project: "home", Playbook: "site", Schedule: "@every 5m", Jitter: 15 * time.Second},
				queue.Job{Project: "home", Playbook: "backup", Schedule: "@every 1h", Jitter: 2 * time.Minute},
				queue.Job{Project: "edge", Playbook: "apply", Schedule: "@every 10m", Jitter: 5 * time.Minute},
			))

			// Queue 1 and Queue 2 share the DB-backed SSHBackoffs store: an SSH failure
			// recorded by Queue 1 immediately pauses scheduled runs on Queue 2 too.
			q1, err := queue.Open(ctx, filepath.Join(dir, "q1.db"), 1,
				func(context.Context, string, string, uuid.UUID, bool) error {
					return fmt.Errorf("dial: %w", playbook.ErrSSHConnection)
				}, zap.NewNop(), queue.WithBackoffStore(st.SSHBackoffs()))
			Expect(err).ToNot(HaveOccurred())
			defer q1.Close()
			Expect(q1.Start(ctx)).To(Succeed())

			q2, err := queue.Open(ctx, filepath.Join(dir, "q2.db"), 1, nil, zap.NewNop(), queue.WithBackoffStore(st.SSHBackoffs()))
			Expect(err).ToNot(HaveOccurred())
			defer q2.Close()

			_, err = q1.EnqueueRun(ctx, "edge", "apply", uuid.Nil, false)
			Expect(err).ToNot(HaveOccurred())
			Eventually(func() bool {
				return q2.ScheduledRunAllowed(ctx, "edge", "apply")
			}, "10s", "50ms").Should(BeFalse())

			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			Expect(q1.Stop(stopCtx)).To(Succeed())
		})
	})

	Describe("shutdown", func() {
		It("keeps the HTTP API serving while in-flight jobs drain and stops it afterwards", func() {
			ctx := context.Background()
			dir := shortTempDir(GinkgoT(), "st-drain-")

			st, err := store.Open(ctx, filepath.Join(dir, "drain.db"))
			Expect(err).ToNot(HaveOccurred())

			started := make(chan struct{}, 1)
			release := make(chan struct{})
			q, err := queue.Open(ctx, filepath.Join(dir, "q.db"), 1,
				func(ctx context.Context, _, _ string, _ uuid.UUID, _ bool) error {
					started <- struct{}{}
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}, zap.NewNop())
			Expect(err).ToNot(HaveOccurred())
			Expect(q.Start(ctx)).To(Succeed())

			_, err = q.EnqueueRun(ctx, "demo", "site", uuid.New(), false)
			Expect(err).ToNot(HaveOccurred())
			Eventually(started, "10s", "20ms").Should(Receive())

			addr := reserveLocalAddr(GinkgoT())
			srv := api.New(&cfg.ServerConfig{ListenAddr: addr, AuthDisable: true}, nil, nil, zap.NewNop())
			httpCtx, cancelHTTP := context.WithCancel(context.Background())
			httpErrCh := make(chan error, 1)
			go func() { httpErrCh <- srv.ListenAndServe(httpCtx) }()

			httpClient := &http.Client{Timeout: time.Second}
			healthURL := "http://" + addr + "/api/v1/health"
			Eventually(func() int {
				resp, err := httpClient.Get(healthURL)
				if err != nil {
					return 0
				}
				_ = resp.Body.Close()
				return resp.StatusCode
			}, "5s", "20ms").Should(Equal(http.StatusOK))

			closedCh := make(chan struct{})
			close(closedCh)
			shutdownDone := make(chan struct{})
			go func() {
				shutdown(func() {}, cancelHTTP, httpErrCh, false,
					closedCh, closedCh, closedCh, closedCh,
					nil, st, q, zap.NewNop())
				close(shutdownDone)
			}()

			// While the job is still running, shutdown must wait and HTTP must stay up.
			Consistently(func() int {
				select {
				case <-shutdownDone:
					return -1
				default:
				}
				resp, err := httpClient.Get(healthURL)
				if err != nil {
					return 0
				}
				_ = resp.Body.Close()
				return resp.StatusCode
			}, "300ms", "50ms").Should(Equal(http.StatusOK))

			// Letting the job finish allows shutdown to stop HTTP and return cleanly.
			close(release)
			Eventually(shutdownDone, "10s", "20ms").Should(BeClosed())
			Expect(httpCtx.Err()).To(MatchError(context.Canceled))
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
			Expect((sandbox.Manifest{Project: "unknown-project"}).WriteFile(manifestPath)).To(Succeed())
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
			cli, err := pool.Dial(dialCtx, sockPath)
			Expect(err).ToNot(HaveOccurred())

			pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer pingCancel()
			Expect(cli.Ping(pingCtx)).To(Succeed())

			// Dispatching a run with an unknown SSH scope exercises the worker's
			// on-demand project refresh callback without invoking Ansible.
			_, err = cli.RunPlaybook(pingCtx, "demo", "demo/unknown-scope", projDir, nil, false, nil)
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

			// Point workdir at a regular file so pool.NewManager fails
			// immediately inside MkdirAll, exercising run()'s fail() cleanup.
			blocker := filepath.Join(dir, "not-a-dir")
			Expect(os.WriteFile(blocker, []byte("x"), 0o600)).To(Succeed())

			srvPath := filepath.Join(dir, "server.yml")
			Expect(os.WriteFile(srvPath, []byte(fmt.Sprintf(
				"listen_addr: \"127.0.0.1:0\"\ndatabase:\n  dsn: %q\nencryption:\n  key: %s\nworkdir: %q\nsandbox:\n  enabled: false\n",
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
    redirect_url: http://%s/api/v1/login/oauth2/callback
`, addr, workdir, dbDSN, testEncKey, housekeepingYAML, addr)), 0o600)).To(Succeed())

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

// --- user CLI integration tests --------------------------------------------

// testEncKey is a valid base64-encoded 32-byte AES key for test server configs.
const testEncKey = "RvqhTgfr7wvM1hvh3GEG8gUr8nBMdYCsxTndUXidwkw="

// writeServerConfig writes a minimal valid server.yml pointing at dsn and
// returns its path.
func writeServerConfig(t GinkgoTInterface, dsn string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.yml")
	content := fmt.Sprintf("database:\n  dsn: %q\nencryption:\n  key: %s\n", dsn, testEncKey)
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	return path
}

// newSQLiteConfig creates a temporary SQLite database path and matching
// server.yml, returning (configPath, dsn).
func newSQLiteConfig(t GinkgoTInterface) (string, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "users.db")
	return writeServerConfig(t, dsn), dsn
}

// openUserStore opens the store at dsn and registers cleanup.
func openUserStore(t GinkgoTInterface, dsn string) *store.DB {
	t.Helper()
	d, err := store.Open(context.Background(), dsn)
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// runUserCmd executes userCmd() with piped stdin/stdout/stderr and optional
// environment overrides. STRANGSIBLE_USER_ADD_PASSWORD is always cleared first
// unless explicitly set in env.
func runUserCmd(t GinkgoTInterface, args []string, stdin string, env map[string]string) (stdout, stderr string, err error) {
	t.Helper()

	origIn, origOut, origErr := os.Stdin, os.Stdout, os.Stderr
	defer func() {
		os.Stdin, os.Stdout, os.Stderr = origIn, origOut, origErr
	}()

	inR, inW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	outR, outW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	errR, errW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())

	_, writeErr := io.WriteString(inW, stdin)
	Expect(writeErr).ToNot(HaveOccurred())
	Expect(inW.Close()).To(Succeed())

	os.Stdin, os.Stdout, os.Stderr = inR, outW, errW

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, outR)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, errR)
	}()

	restoreEnv := applyTempEnv(env)
	defer restoreEnv()

	cmd := userCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()

	_ = outW.Close()
	_ = errW.Close()
	_ = inR.Close()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	return outBuf.String(), errBuf.String(), err
}

// openPTY allocates a Linux master/slave pseudo-terminal pair with ECHO
// disabled on the slave so pre-queued or prompt-driven test input is not echoed
// back to the master.
func openPTY(t GinkgoTInterface) (master, slave *os.File) {
	t.Helper()
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skip(fmt.Sprintf("cannot open /dev/ptmx: %v", err))
	}
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("unlock pty: %v", err)
	}
	ptn, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("get pty number: %v", err)
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptn)
	slaveFD, err := unix.Open(slavePath, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("open pty slave %q: %v", slavePath, err)
	}
	if termios, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS); err == nil {
		termios.Lflag &^= unix.ECHO
		_ = unix.IoctlSetTermios(slaveFD, unix.TCSETS, termios)
	}
	return os.NewFile(uintptr(masterFD), "/dev/ptmx"), os.NewFile(uintptr(slaveFD), slavePath)
}

// runUserCmdPTY executes userCmd() with os.Stdin attached to a real Linux PTY
// slave, feeding one line from responses for each password prompt emitted on
// stderr. When responses is exhausted at a prompt, the master end is closed so
// term.ReadPassword observes an error instead of blocking.
func runUserCmdPTY(t GinkgoTInterface, args []string, responses []string, env map[string]string) (stdout, stderr string, err error) {
	t.Helper()

	master, slave := openPTY(t)
	var masterOnce sync.Once
	closeMaster := func() {
		masterOnce.Do(func() { _ = master.Close() })
	}
	defer closeMaster()
	defer func() { _ = slave.Close() }()

	origIn, origOut, origErr := os.Stdin, os.Stdout, os.Stderr
	defer func() {
		os.Stdin, os.Stdout, os.Stderr = origIn, origOut, origErr
	}()

	outR, outW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	errR, errW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())

	os.Stdin, os.Stdout, os.Stderr = slave, outW, errW

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, outR)
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 256)
		handled := 0
		for {
			n, rerr := errR.Read(buf)
			if n > 0 {
				errBuf.Write(buf[:n])
				cur := errBuf.String()
				prompts := strings.Count(cur, "New password: ") + strings.Count(cur, "Confirm password: ")
				for handled < prompts {
					if handled < len(responses) {
						_, _ = io.WriteString(master, responses[handled]+"\n")
					} else {
						closeMaster()
					}
					handled++
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	restoreEnv := applyTempEnv(env)
	defer restoreEnv()

	cmd := userCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()

	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	return outBuf.String(), errBuf.String(), err
}

// applyTempEnv clears userAddPasswordEnv and applies overrides, returning a
// cleanup function that restores the previous environment state.
func applyTempEnv(overrides map[string]string) func() {
	keys := map[string]struct{}{userAddPasswordEnv: {}}
	for k := range overrides {
		keys[k] = struct{}{}
	}
	type saved struct {
		val string
		ok  bool
	}
	prev := make(map[string]saved, len(keys))
	for k := range keys {
		v, ok := os.LookupEnv(k)
		prev[k] = saved{val: v, ok: ok}
	}
	_ = os.Unsetenv(userAddPasswordEnv)
	for k, v := range overrides {
		_ = os.Setenv(k, v)
	}
	return func() {
		for k, s := range prev {
			if s.ok {
				_ = os.Setenv(k, s.val)
			} else {
				_ = os.Unsetenv(k)
			}
		}
	}
}

var _ = Describe("user CLI commands", func() {
	Describe("add", func() {
		It("creates a user with --password-stdin and verifies the stored hash", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"s3cret-pass\r\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Name).To(Equal("alice"))
			Expect(u.Roles).To(BeEmpty())
			Expect(auth.VerifyPassword(u.Hash, "s3cret-pass")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "wrong")).To(BeFalse())
		})

		It("reads the password from STRANGSIBLE_USER_ADD_PASSWORD and gives --password-stdin precedence", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				"", map[string]string{userAddPasswordEnv: "from-env"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "bob"},
				"from-stdin\n", map[string]string{userAddPasswordEnv: "from-env"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"bob\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			alice, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(auth.VerifyPassword(alice.Hash, "from-env")).To(BeTrue())

			bob, err := d.Users().GetUser(context.Background(), "bob")
			Expect(err).ToNot(HaveOccurred())
			Expect(auth.VerifyPassword(bob.Hash, "from-stdin")).To(BeTrue())
			Expect(auth.VerifyPassword(bob.Hash, "from-env")).To(BeFalse())
		})

		It("accepts repeatable, comma-separated and mixed-case --role flags", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "Admin,user", "--role", " secret-manager ", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin", "user", "secret-manager"}))
		})

		It("prompts on a terminal, retries empty and mismatched passwords, then creates the user", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, stderr, err := runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--role", "admin", "alice"},
				[]string{"", "first-try", "mismatch", "tty-secret", "tty-secret"},
				nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))
			Expect(stderr).To(ContainSubstring("New password: "))
			Expect(stderr).To(ContainSubstring("the password must not be empty"))
			Expect(stderr).To(ContainSubstring("Confirm password: "))
			Expect(stderr).To(ContainSubstring("the passwords do not match, try again"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin"}))
			Expect(auth.VerifyPassword(u.Hash, "tty-secret")).To(BeTrue())
		})

		It("fails cleanly when the terminal closes during the initial or confirmation prompt", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				nil, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))

			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				[]string{"only-first-line"}, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))
		})

		It("rejects empty --password-stdin, non-terminal stdin without env, invalid roles, duplicates and bad inputs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			// Empty --password-stdin.
			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("the password must not be empty")))

			// Non-terminal stdin with neither --password-stdin nor env var.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				"ignored\n", nil)
			Expect(err).To(MatchError(And(
				ContainSubstring("stdin is not a terminal"),
				ContainSubstring(userAddPasswordEnv),
				ContainSubstring("--password-stdin"),
			)))

			// Invalid role.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "root", "alice"},
				"pw\n", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid --role")))

			// Missing required -s flag.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Missing username argument.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin"},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Invalid server config path.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))

			// Blank username.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "   "},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Duplicate username.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"pw2\n", nil)
			Expect(err).To(MatchError(ContainSubstring("already exists")))
		})
	})

	Describe("list", func() {
		It("prints nothing for an empty database and lists users alphabetically with roles", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(BeEmpty())

			// Insert out of alphabetical order to verify sorted output.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "carol"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin,user", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "bob"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\t\ncarol\tviewer\n"))
		})

		It("rejects unexpected positional arguments and invalid configs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath, "extra"}, "", nil)
			Expect(err).To(HaveOccurred())

			_, _, err = runUserCmd(GinkgoT(),
				[]string{"list", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml")}, "", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("update", func() {
		It("updates roles without changing the password, and clears roles with --role \"\"", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "alice"},
				"initial-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "admin", "--role", "user", "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin", "user"}))
			Expect(auth.VerifyPassword(u.Hash, "initial-pw")).To(BeTrue())

			// Passing --role "" clears the stored roles while preserving the password.
			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "", "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(BeEmpty())
			Expect(auth.VerifyPassword(u.Hash, "initial-pw")).To(BeTrue())
		})

		It("updates the password via --password-stdin without touching roles, and supports updating both", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "user", "alice"},
				"old-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--password-stdin", "alice"},
				"new-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "new-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "old-pw")).To(BeFalse())

			// Update both roles and password in a single invocation.
			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "secret-manager", "--password-stdin", "alice"},
				"third-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"secret-manager"}))
			Expect(auth.VerifyPassword(u.Hash, "third-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "new-pw")).To(BeFalse())
		})

		It("supports interactive terminal password updates and empty answers that keep the current password", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "alice"},
				"pw-1\n", nil)
			Expect(err).ToNot(HaveOccurred())

			// Blank answer on a TTY keeps the current password; with --role, roles still update.
			stdout, stderr, err := runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "user", "alice"},
				[]string{""}, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))
			Expect(stderr).To(ContainSubstring("New password: "))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "pw-1")).To(BeTrue())

			// Blank answer without --role reports nothing to change.
			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				[]string{""}, nil)
			Expect(err).To(MatchError(ContainSubstring("nothing to change")))

			// Entering a new password + confirmation updates the password and keeps roles.
			stdout, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				[]string{"pw-2", "pw-2"}, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "pw-2")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "pw-1")).To(BeFalse())

			// Closed terminal returns a read error.
			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				nil, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))
		})

		It("rejects no-op updates, empty --password-stdin, invalid roles, unknown users and bad configs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			// Nothing to change on a non-terminal without flags.
			_, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("nothing to change")))

			// Empty --password-stdin.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--password-stdin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("the new password must not be empty")))

			// Invalid role.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "superuser", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid --role")))

			// Nonexistent user.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "admin", "ghost"},
				"", nil)
			Expect(err).To(MatchError(`user "ghost" not found`))

			// Invalid server config.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "--role", "admin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("remove", func() {
		It("deletes an existing user and reports not found for missing users", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"remove", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("removed user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			_, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).To(MatchError(auth.ErrNotFound))

			// Removing again reports not found.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"remove", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).To(MatchError(`user "alice" not found`))

			// Invalid server config.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"remove", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("PostgreSQL lifecycle", func() {
		It("runs add, list, update and remove against a PostgreSQL database", func() {
			dsn := testutil.TestDSN(GinkgoT(), "user-cli")
			cfgPath := writeServerConfig(GinkgoT(), dsn)

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin,user", "alice"},
				"pg-secret\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--role", "viewer", "bob"},
				"", map[string]string{userAddPasswordEnv: "bob-env-pw"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"bob\"\n"))

			// Duplicate add fails on PostgreSQL unique constraint.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"other\n", nil)
			Expect(err).To(MatchError(ContainSubstring("already exists")))

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\tviewer\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "secret-manager", "--password-stdin", "bob"},
				"bob-new-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"bob\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			bob, err := d.Users().GetUser(context.Background(), "bob")
			Expect(err).ToNot(HaveOccurred())
			Expect(bob.Roles).To(Equal([]string{"secret-manager"}))
			Expect(auth.VerifyPassword(bob.Hash, "bob-new-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(bob.Hash, "bob-env-pw")).To(BeFalse())

			// Clear roles on bob.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "", "bob"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\t\n"))

			// Remove both users and confirm the list is empty.
			stdout, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "alice"}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("removed user \"alice\"\n"))

			_, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "alice"}, "", nil)
			Expect(err).To(MatchError(`user "alice" not found`))

			_, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "bob"}, "", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(BeEmpty())
		})
	})
})

var _ = Describe("webhook-key CLI", func() {
	runWebhookKeyCmd := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := webhookKeyCmd()
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		cmd.SetOut(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	It("generates a webhook key for an existing project and stores its hash", func() {
		cfgPath, dsn := newSQLiteConfig(GinkgoT())
		d := openUserStore(GinkgoT(), dsn)
		ctx := context.Background()
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "demo"}})).To(Succeed())

		out, err := runWebhookKeyCmd("generate", "-s", cfgPath, "demo", "github-ci")
		Expect(err).ToNot(HaveOccurred())
		raw := strings.TrimSpace(out)
		Expect(raw).To(HavePrefix(auth.WebhookKeyPrefix))

		pid, err := d.ProjectID(ctx, "demo")
		Expect(err).ToNot(HaveOccurred())
		rec, err := d.LookupWebhookKey(ctx, pid, raw)
		Expect(err).ToNot(HaveOccurred())
		Expect(rec.Name).To(Equal("github-ci"))
	})

	It("rejects duplicate key names, unknown projects, empty names, missing args and invalid configs", func() {
		cfgPath, dsn := newSQLiteConfig(GinkgoT())
		d := openUserStore(GinkgoT(), dsn)
		Expect(d.SyncProjects(context.Background(), []cfg.ProjectConfig{{Name: "demo"}})).To(Succeed())

		_, err := runWebhookKeyCmd("generate", "-s", cfgPath, "demo", "ci")
		Expect(err).ToNot(HaveOccurred())

		// Duplicate key name on the same project.
		_, err = runWebhookKeyCmd("generate", "-s", cfgPath, "demo", "ci")
		Expect(err).To(MatchError(ContainSubstring("already exists")))

		// Unknown project.
		_, err = runWebhookKeyCmd("generate", "-s", cfgPath, "missing-proj", "ci")
		Expect(err).To(MatchError(ContainSubstring("not found")))

		// Empty key name.
		_, err = runWebhookKeyCmd("generate", "-s", cfgPath, "demo", "   ")
		Expect(err).To(MatchError(ContainSubstring("empty")))

		// Missing positional arguments.
		_, err = runWebhookKeyCmd("generate", "-s", cfgPath, "demo")
		Expect(err).To(HaveOccurred())

		// Invalid server config.
		_, err = runWebhookKeyCmd("generate", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "demo", "ci")
		Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
	})

	It("deletes an existing webhook key and reports errors for missing keys, projects or configs", func() {
		cfgPath, dsn := newSQLiteConfig(GinkgoT())
		d := openUserStore(GinkgoT(), dsn)
		ctx := context.Background()
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "demo"}})).To(Succeed())

		out, err := runWebhookKeyCmd("generate", "-s", cfgPath, "demo", "github-ci")
		Expect(err).ToNot(HaveOccurred())
		raw := strings.TrimSpace(out)

		out, err = runWebhookKeyCmd("delete", "-s", cfgPath, "demo", "github-ci")
		Expect(err).ToNot(HaveOccurred())
		Expect(out).To(Equal("deleted webhook key \"github-ci\" from project \"demo\"\n"))

		pid, err := d.ProjectID(ctx, "demo")
		Expect(err).ToNot(HaveOccurred())
		_, err = d.LookupWebhookKey(ctx, pid, raw)
		Expect(err).To(MatchError(store.ErrNotFound))

		// Deleting again reports not found.
		_, err = runWebhookKeyCmd("delete", "-s", cfgPath, "demo", "github-ci")
		Expect(err).To(MatchError(`webhook key "github-ci" not found in project "demo"`))

		// Unknown project.
		_, err = runWebhookKeyCmd("delete", "-s", cfgPath, "missing-proj", "github-ci")
		Expect(err).To(MatchError(ContainSubstring("not found")))

		// Missing positional arguments.
		_, err = runWebhookKeyCmd("delete", "-s", cfgPath, "demo")
		Expect(err).To(HaveOccurred())

		// Invalid server config.
		_, err = runWebhookKeyCmd("delete", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "demo", "github-ci")
		Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
	})
})
