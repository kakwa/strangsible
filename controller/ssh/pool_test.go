package ssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// writeKeyPEM generates an ed25519 key and writes its PEM to dir; it returns
// the file path and the public key.
func writeKeyPEM(t GinkgoTInterface, dir string) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate key: %v", err))
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		Fail(fmt.Sprintf("marshal key: %v", err))
	}
	path := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		Fail(fmt.Sprintf("write key: %v", err))
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		Fail(fmt.Sprintf("public key: %v", err))
	}
	return path, pub
}

// testServer is a minimal in-process sshd for the manager tests. It accepts
// any public key, runs exec requests through /bin/sh in its root directory,
// and serves the sftp subsystem from the same directory.
type testServer struct {
	root   string
	ln     net.Listener
	signer ssh.Signer

	open atomic.Int64
}

func newTestServer(t GinkgoTInterface) *testServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate host key: %v", err))
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		Fail(fmt.Sprintf("host signer: %v", err))
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		Fail(fmt.Sprintf("listen: %v", err))
	}
	ts := &testServer{root: t.TempDir(), ln: ln, signer: signer}
	go ts.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return ts
}

// addr returns the host and port of the listener.
func (ts *testServer) addr() (string, int) {
	host, port, _ := net.SplitHostPort(ts.ln.Addr().String())
	p, _ := strconv.Atoi(port)
	return host, p
}

func (ts *testServer) serve() {
	for {
		conn, err := ts.ln.Accept()
		if err != nil {
			return
		}
		ts.open.Add(1)
		go func() {
			defer ts.open.Add(-1)
			ts.handleConn(conn)
		}()
	}
}

func (ts *testServer) handleConn(conn net.Conn) {
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	cfg.AddHostKey(ts.signer)
	sc, channels, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go func() { // global requests (keepalive, ...) are not used by the tests
		for req := range reqs {
			if req.WantReply {
				req.Reply(false, nil)
			}
		}
	}()
	for newCh := range channels {
		if newCh.ChannelType() != "session" {
			newCh.Reject(ssh.UnknownChannelType, "unsupported channel type")
			continue
		}
		ch, reqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go ts.handleSession(ch, reqs)
	}
}

func (ts *testServer) handleSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		switch req.Type {
		case "env", "pty-req":
			if req.WantReply {
				req.Reply(true, nil)
			}
		case "exec":
			if req.WantReply {
				req.Reply(true, nil)
			}
			go ts.runCommand(ch, req.Payload)
		case "subsystem":
			var payload struct{ Name string }
			ssh.Unmarshal(req.Payload, &payload)
			if payload.Name != "sftp" {
				if req.WantReply {
					req.Reply(false, nil)
				}
				continue
			}
			if req.WantReply {
				req.Reply(true, nil)
			}
			go func() {
				srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(ts.root))
				if err != nil {
					_ = ch.Close()
					return
				}
				// Serve returns once the client sends EXIT_STATUS or the
				// channel dies; like a real sshd, close the channel afterwards
				// so the client's pipe goroutines see EOF.
				_ = srv.Serve()
				_ = ch.Close()
			}()
		}
	}
}

// runCommand runs the exec payload through /bin/sh in the server's root,
// exactly like a real sshd, and sends the exit status on the channel.
func (ts *testServer) runCommand(ch ssh.Channel, payload []byte) {
	var msg struct{ Command string }
	ssh.Unmarshal(payload, &msg)

	// The channel itself is the child's stdio, exactly like a real sshd.
	// os/exec spawns copy goroutines for cmd.Stdout/stderr and cmd.Run
	// (via Wait) does not return until they have finished, so all channel
	// writes are complete before the exit status is sent. Using StdoutPipe
	// instead would race: Wait closes the pipe as soon as the process exits,
	// which can happen before the copy goroutine has read the buffered bytes.
	cmd := exec.Command("/bin/sh", "-c", msg.Command)
	cmd.Dir = ts.root
	cmd.Stdout = ch
	cmd.Stderr = ch.Stderr()
	cmd.Stdin = ch
	err := cmd.Run()

	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 127
		}
	}
	sendExitStatus(ch, code)
}

func sendExitStatus(ch ssh.Channel, code int) {
	var payload struct{ Status uint32 }
	payload.Status = uint32(code)
	// The client does not reply to exit-status; send it without a reply.
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(payload))
	_ = ch.Close()
}

// newTestManager builds a manager that dials ts with a fresh static key.
func newTestManager(t GinkgoTInterface, ts *testServer) (*Manager, Endpoint) {
	t.Helper()
	keyPath, _ := writeKeyPEM(t, t.TempDir())
	host, port := ts.addr()
	mgr, err := New(cfg.SSHConfig{
		User:           "test",
		Port:           port,
		PrivateKeyFile: keyPath,
		HostKeyPolicy:  cfg.PolicyInsecure,
	})
	if err != nil {
		Fail(fmt.Sprintf("New: %v", err))
	}
	return mgr, Endpoint{Host: host, Port: port}
}

var _ = Describe("Manager pool", func() {
	var (
		ts  *testServer
		mgr *Manager
		ep  Endpoint
	)

	BeforeEach(func() {
		ts = newTestServer(GinkgoT())
		mgr, ep = newTestManager(GinkgoT(), ts)
	})
	AfterEach(func() { mgr.Close() })

	Describe("Exec", func() {
		It("captures stdout of a successful command", func() {
			res, err := mgr.Exec(ep, "echo hello", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.ReturnCode).To(Equal(0))
			Expect(res.Stdout).To(Equal([]byte("hello\n")))
		})

		It("captures stderr and the working directory is the server root", func() {
			res, err := mgr.Exec(ep, "echo boom 1>&2 && pwd", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.Stderr).To(ContainSubstring("boom"))
			Expect(res.Stdout).To(ContainSubstring(ts.root))
		})

		It("returns non-zero exit codes without an error", func() {
			res, err := mgr.Exec(ep, "exit 3", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.ReturnCode).To(Equal(3))
		})

		It("streams stdin to the command", func() {
			res, err := mgr.Exec(ep, "cat", []byte("ping"))
			Expect(err).ToNot(HaveOccurred())
			Expect(res.Stdout).To(Equal([]byte("ping")))
		})

		It("fails on an unreachable endpoint", func() {
			_, err := mgr.Exec(Endpoint{Host: "127.0.0.1", Port: 1}, "echo hi", nil)
			Expect(err).To(HaveOccurred())
		})

		It("fails on an empty host", func() {
			_, err := mgr.Exec(Endpoint{Host: ""}, "echo hi", nil)
			Expect(err).To(HaveOccurred())
		})

		It("reuses one pooled connection across calls", func() {
			for i := 0; i < 3; i++ {
				_, err := mgr.Exec(ep, "true", nil)
				Expect(err).ToNot(HaveOccurred())
			}
			stats := mgr.Stats()
			Expect(stats.ActiveConnections).To(Equal(1))
			Expect(stats.TotalDials).To(Equal(1))
			Expect(ts.open.Load()).To(Equal(int64(1)))
		})

		It("shares the pooled connection across concurrent tasks", func() {
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer GinkgoRecover()
					defer wg.Done()
					res, err := mgr.Exec(ep, "echo ok", nil)
					Expect(err).ToNot(HaveOccurred())
					Expect(res.Stdout).To(Equal([]byte("ok\n")))
				}()
			}
			wg.Wait()
			stats := mgr.Stats()
			Expect(stats.ActiveConnections).To(Equal(1))
			Expect(stats.TotalDials).To(Equal(1))
		})

		It("retires an in-use connection on drop and closes it on release", func() {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, err := mgr.Exec(ep, "sleep 0.3", nil)
				Expect(err).ToNot(HaveOccurred())
			}()

			Eventually(func() int64 { return ts.open.Load() }, 2*time.Second).Should(Equal(int64(1)))
			mgr.drop(ep) // retire while the exec is still in flight
			<-done       // release closes the retired client

			Eventually(func() int64 { return ts.open.Load() }, 2*time.Second).Should(Equal(int64(0)))

			// The next exec dials a fresh connection.
			_, err := mgr.Exec(ep, "echo again", nil)
			Expect(err).ToNot(HaveOccurred())
			stats := mgr.Stats()
			Expect(stats.TotalDials).To(Equal(2))
			Eventually(func() int64 { return ts.open.Load() }, 2*time.Second).Should(Equal(int64(1)))
		})
	})

	Describe("SFTP", func() {
		It("puts a file with a mode and fetches it back", func() {
			err := mgr.Put(ep, "file.txt", []byte("payload"), 0o640)
			Expect(err).ToNot(HaveOccurred())

			fi, err := os.Stat(filepath.Join(ts.root, "file.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(fi.Mode().Perm()).To(Equal(os.FileMode(0o640)))

			content, err := mgr.Fetch(ep, "file.txt")
			Expect(err).ToNot(HaveOccurred())
			Expect(content).To(Equal([]byte("payload")))
		})

		It("fetches a missing file as an error", func() {
			_, err := mgr.Fetch(ep, "missing.txt")
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("Rsync", func() {
		var local string

		BeforeEach(func() {
			if _, err := exec.LookPath("rsync"); err != nil {
				Skip("rsync binary not available")
			}
			local = GinkgoT().TempDir()
		})

		It("pushes a directory to the remote host", func() {
			Expect(os.WriteFile(filepath.Join(local, "a.txt"), []byte("hello"), 0o644)).To(Succeed())

			// The trailing slash copies the directory's contents into dest.
			res, err := mgr.Rsync(ep, []string{"-a"}, local+"/", "dest", true, "rsync")
			Expect(err).ToNot(HaveOccurred())
			Expect(res.ReturnCode).To(Equal(0))

			data, err := os.ReadFile(filepath.Join(ts.root, "dest", "a.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(data).To(Equal([]byte("hello")))
		})

		It("pulls a file from the remote host and reports the receiver stats", func() {
			Expect(os.WriteFile(filepath.Join(ts.root, "remote.txt"), []byte("remote"), 0o644)).To(Succeed())

			res, err := mgr.Rsync(ep, []string{"-a"}, local, "remote.txt", false, "rsync")
			Expect(err).ToNot(HaveOccurred())

			data, err := os.ReadFile(filepath.Join(local, "remote.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(data).To(Equal([]byte("remote")))
			Expect(res.FilesCreated).To(Equal(int64(1)))
			Expect(res.Files).To(Equal(int64(1)))
			Expect(res.Changed).To(BeTrue())
		})

		It("counts deletions on a push with --delete", func() {
			Expect(os.MkdirAll(filepath.Join(ts.root, "dest"), 0o755)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(ts.root, "dest", "old.txt"), []byte("old"), 0o644)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(local, "new.txt"), []byte("new"), 0o644)).To(Succeed())

			// -v makes the remote receiver log its deletions; those lines are
			// multiplexed back to the client and counted as FilesDeleted.
			res, err := mgr.Rsync(ep, []string{"-a", "-v", "--delete"}, local+"/", "dest", true, "rsync")
			Expect(err).ToNot(HaveOccurred())
			Expect(res.FilesDeleted).To(Equal(int64(1)))
			Expect(res.Deletions).To(Equal(int64(1)))
			Expect(res.Stderr).To(ContainSubstring("deleting old.txt"))
			Expect(res.Changed).To(BeTrue())

			_, err = os.Stat(filepath.Join(ts.root, "dest", "old.txt"))
			Expect(os.IsNotExist(err)).To(BeTrue())
		})

		It("fails with diagnostics when the transfer fails", func() {
			// The remote directory exists as a file, so the transfer cannot
			// create its destination.
			Expect(os.WriteFile(filepath.Join(ts.root, "dest"), []byte("not a dir"), 0o644)).To(Succeed())

			_, err := mgr.Rsync(ep, []string{"-a"}, local, "dest", true, "rsync")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("rsync"))
		})
	})
})

var _ = Describe("Manager construction", func() {
	It("builds a manager from a static key file", func() {
		ts := newTestServer(GinkgoT())
		mgr, _ := newTestManager(GinkgoT(), ts)
		Expect(mgr).ToNot(BeNil())
		mgr.Close()
	})

	It("fails when the private key file does not exist", func() {
		_, err := New(cfg.SSHConfig{
			User:           "test",
			PrivateKeyFile: "/nonexistent/id_ed25519",
			HostKeyPolicy:  cfg.PolicyInsecure,
		})
		Expect(err).To(HaveOccurred())
	})

	It("fails when the agent is enabled but no socket is set", func() {
		GinkgoT().Setenv("SSH_AUTH_SOCK", "")
		_, err := New(cfg.SSHConfig{
			User:          "test",
			UseAgent:      true,
			HostKeyPolicy: cfg.PolicyInsecure,
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("SSH_AUTH_SOCK"))
	})

	It("registers additional signer providers", func() {
		provider := &staticSignerProvider{signers: []ssh.Signer{}}
		mgr, err := New(cfg.SSHConfig{User: "test", HostKeyPolicy: cfg.PolicyInsecure},
			WithSigners(provider), WithHostKeys(nil, "home"))
		Expect(err).ToNot(HaveOccurred())
		Expect(mgr.providers).To(HaveLen(2)) // static primary + registered
		Expect(mgr.hostKeyProject).To(Equal("home"))
		mgr.Close()
	})

	It("fails on a host key policy that needs a store", func() {
		_, err := New(cfg.SSHConfig{User: "test", HostKeyPolicy: cfg.PolicyAPI})
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("countDeletions", func() {
	It("counts only lines that start with deleting", func() {
		stderr := "deleting old.txt\ndeleting other.txt\nsent 10 bytes\n"
		Expect(countDeletions(stderr)).To(Equal(int64(2)))
		Expect(countDeletions("nothing here")).To(Equal(int64(0)))
		Expect(countDeletions("")).To(Equal(int64(0)))
	})
})

var _ = Describe("stderrTail", func() {
	It("keeps the last 4 KiB of a long buffer", func() {
		buf := strings.Repeat("x", 8192) + "tail"
		out := stderrTail([]byte(buf))
		Expect(len(out)).To(BeNumerically("<=", 4096))
		Expect(out).To(HaveSuffix("tail"))
	})

	It("trims short buffers", func() {
		Expect(stderrTail([]byte("  hi\n"))).To(Equal("hi"))
	})
})
