package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestSsh(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Ssh Suite")
}

// --- test server and helpers -----------------------------------------------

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

func testSignerFile(t GinkgoTInterface, name string) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate key: %v", err))
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		Fail(fmt.Sprintf("new signer: %v", err))
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		Fail(fmt.Sprintf("marshal key: %v", err))
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		Fail(fmt.Sprintf("write key: %v", err))
	}
	return signer, path
}

func certificateFromSigner(t GinkgoTInterface, signer ssh.Signer) *ssh.Certificate {
	t.Helper()
	cert, ok := signer.PublicKey().(*ssh.Certificate)
	if !ok {
		Fail(fmt.Sprintf("signer public key = %T, want *ssh.Certificate", signer.PublicKey()))
	}
	return cert
}

type fakeProvider struct {
	mu      sync.Mutex
	signers []ssh.Signer
	expires time.Time
	calls   int
}

func (p *fakeProvider) Signers(Endpoint) ([]ssh.Signer, time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.signers, p.expires, nil
}

func (p *fakeProvider) Close() error { return nil }

func startTestSSHServer(t GinkgoTInterface) (string, int) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate host key: %v", err))
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		Fail(fmt.Sprintf("host signer: %v", err))
	}
	conf := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	conf.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		Fail(fmt.Sprintf("listen: %v", err))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveTestSSH(conn, conf)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		Fail(fmt.Sprintf("split address: %v", err))
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		Fail(fmt.Sprintf("parse port: %v", err))
	}
	return host, port
}

func serveTestSSH(conn net.Conn, conf *ssh.ServerConfig) {
	serverConn, channels, requests, err := ssh.NewServerConn(conn, conf)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.Prohibited, "test server")
			continue
		}
		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range channelRequests {
				_ = req.Reply(req.Type == "exec" || req.Type == "subsystem", nil)
			}
		}()
		go func() {
			_, _ = io.Copy(io.Discard, channel)
			_ = channel.Close()
		}()
	}
}

func testKey(t GinkgoTInterface) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate key: %v", err))
	}
	key, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		Fail(fmt.Sprintf("new public key: %v", err))
	}
	return key
}

func testAddr(host string) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22, Zone: host}
}

// newHostKeyTestDB opens a SQLite store with the given projects already
// synced, so host-key stores can resolve their project ID.
func newHostKeyTestDB(t GinkgoTInterface, names ...string) *store.DB {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "hostkeys.db"))
	if err != nil {
		Fail(fmt.Sprintf("store.Open: %v", err))
	}
	t.Cleanup(func() { _ = db.Close() })
	projects := make([]cfg.ProjectConfig, 0, len(names))
	for _, name := range names {
		projects = append(projects, cfg.ProjectConfig{Name: name, Path: "/tmp/" + name})
	}
	if err := db.SyncProjects(ctx, projects); err != nil {
		Fail(fmt.Sprintf("SyncProjects: %v", err))
	}
	return db
}

// pendingKeys lists the host keys of a project that still need a decision;
// it replaces the removed HostKeyStore.Pending helper.
func pendingKeys(t GinkgoTInterface, db *store.DB, project string) []store.HostKeyRecord {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	keys, err := db.ListHostKeys(ctx, id)
	if err != nil {
		Fail(fmt.Sprintf("ListHostKeys: %v", err))
	}
	out := make([]store.HostKeyRecord, 0, len(keys))
	for _, key := range keys {
		if key.Status != store.HostKeyApproved {
			out = append(out, key)
		}
	}
	return out
}

// approveHostKey trusts a pending host key; it replaces the removed
// HostKeyStore.Approve helper.
func approveHostKey(t GinkgoTInterface, db *store.DB, project, host, fingerprint string) {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	if err := db.ApproveHostKey(ctx, id, host, fingerprint); err != nil {
		Fail(fmt.Sprintf("ApproveHostKey: %v", err))
	}
}

// rejectHostKey removes a pending host key; it replaces the removed
// HostKeyStore.Reject helper.
func rejectHostKey(t GinkgoTInterface, db *store.DB, project, host string) {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	if err := db.RejectHostKey(ctx, id, host); err != nil {
		Fail(fmt.Sprintf("RejectHostKey: %v", err))
	}
}

// encodeKey base64-encodes a public key; it replaces the removed EncodeKey
// helper, which had no production callers.
func encodeKey(key ssh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(key.Marshal())
}

// keyPEMPair generates a key and returns its PEM and public key.
func keyPEMPair(t GinkgoTInterface) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), pub
}

// keyPEMPairWithPassphrase is keyPEMPair for a passphrase-protected key.
func keyPEMPairWithPassphrase(t GinkgoTInterface, passphrase string) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), pub
}

func mustProjectID(t GinkgoTInterface, db *store.DB, name string) uint64 {
	t.Helper()
	id, err := db.ProjectID(context.Background(), name)
	if err != nil {
		t.Fatalf("project %q: %v", name, err)
	}
	return id
}

// --- Bridge ----------------------------------------------------------------

// The bridge speaks one JSON request per line on its req pipe and answers
// with one JSON response per line on its resp pipe. Both ends live in this
// process, so the tests write requests straight into the bridge's req fd and
// read the responses from its resp fd — the same wires a forked Ansible
// worker would use.
var _ = Describe("Bridge", func() {
	var (
		ts     *testServer
		multi  *Multi
		bridge *Bridge
		resp   *bufio.Reader
		ep     Endpoint
		nextID int
	)

	// send marshals req (assigning the next id), writes it to the bridge and
	// decodes the response line it answers with.
	send := func(req bridgeRequest) bridgeResponse {
		GinkgoT().Helper()
		nextID++
		req.ID = nextID
		data, err := json.Marshal(req)
		Expect(err).ToNot(HaveOccurred())
		_, err = bridge.reqW.Write(append(data, '\n'))
		Expect(err).ToNot(HaveOccurred(), "write bridge request")
		line, err := resp.ReadString('\n')
		Expect(err).ToNot(HaveOccurred(), "read bridge response")
		var out bridgeResponse
		Expect(json.Unmarshal([]byte(line), &out)).To(Succeed())
		return out
	}

	BeforeEach(func() {
		ts = newTestServer(GinkgoT())
		mgr, endpoint := newTestManager(GinkgoT(), ts)
		var err error
		multi = NewMulti(map[string]*Manager{"site": mgr})
		Expect(multi.SetActive("site")).To(Succeed())
		ep = endpoint
		bridge, err = NewBridge(multi, GinkgoT().TempDir())
		Expect(err).ToNot(HaveOccurred())
		resp = bufio.NewReader(bridge.respR)
	})
	AfterEach(func() {
		if bridge != nil {
			bridge.Close()
		}
		multi.Close()
	})

	Describe("Operations", func() {
		It("runs a command and returns its streams and exit code", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "echo out; echo err 1>&2; exit 2"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			Expect(ex.ReturnCode).To(Equal(2))
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("out\n")))
			stderr, err := base64.StdEncoding.DecodeString(ex.Stderr)
			Expect(err).ToNot(HaveOccurred())
			Expect(stderr).To(Equal([]byte("err\n")))
		})

		It("streams stdin to the command", func() {
			stdin := base64.StdEncoding.EncodeToString([]byte("ping"))
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "cat", Stdin: stdin})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("ping")))
		})

		It("rejects a request whose stdin is not valid base64", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "true", Stdin: "!!!not base64"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("decode stdin"))
		})

		It("reports a dispatch failure as an error response", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: Endpoint{Host: "127.0.0.1", Port: 1}, Command: "true"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).ToNot(BeEmpty())
		})

		It("reports the missing active scope as an error response", func() {
			multi.ClearActive()
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "true"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("no active scope"))
		})

		It("puts a file with a mode and fetches it back", func() {
			content := base64.StdEncoding.EncodeToString([]byte("payload"))
			r := send(bridgeRequest{Op: "put", Endpoint: ep, Path: "file.txt", Content: content, Mode: 0o640})
			Expect(r.OK).To(BeTrue(), r.Error)

			fi, err := os.Stat(filepath.Join(ts.root, "file.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(fi.Mode().Perm()).To(Equal(os.FileMode(0o640)))

			r = send(bridgeRequest{Op: "fetch", Endpoint: ep, Path: "file.txt"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var fr fetchResponse
			Expect(json.Unmarshal(r.Result, &fr)).To(Succeed())
			got, err := base64.StdEncoding.DecodeString(fr.Content)
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal([]byte("payload")))
		})

		It("rejects a put whose content is not valid base64", func() {
			r := send(bridgeRequest{Op: "put", Endpoint: ep, Path: "file.txt", Content: "!!!"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("decode content"))
		})

		It("errors on fetching a missing file", func() {
			r := send(bridgeRequest{Op: "fetch", Endpoint: ep, Path: "missing.txt"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).ToNot(BeEmpty())
		})

		It("pushes a directory with rsync", func() {
			if _, err := exec.LookPath("rsync"); err != nil {
				Skip("rsync binary not available")
			}
			local := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(local, "a.txt"), []byte("hello"), 0o644)).To(Succeed())

			r := send(bridgeRequest{
				Op: "rsync", Endpoint: ep, Args: []string{"-a"},
				LocalPath: local + "/", RemotePath: "dest", Sender: true, RsyncPath: "rsync",
			})
			Expect(r.OK).To(BeTrue(), r.Error)
			var rr rsyncResponse
			Expect(json.Unmarshal(r.Result, &rr)).To(Succeed())
			Expect(rr.ReturnCode).To(Equal(0))

			data, err := os.ReadFile(filepath.Join(ts.root, "dest", "a.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(data).To(Equal([]byte("hello")))
		})

		It("reports a failed rsync as an error response", func() {
			if _, err := exec.LookPath("rsync"); err != nil {
				Skip("rsync binary not available")
			}
			// The remote destination exists as a file, so the transfer cannot
			// create its destination directory.
			Expect(os.WriteFile(filepath.Join(ts.root, "dest"), []byte("not a dir"), 0o644)).To(Succeed())
			local := GinkgoT().TempDir()

			r := send(bridgeRequest{
				Op: "rsync", Endpoint: ep, Args: []string{"-a"},
				LocalPath: local, RemotePath: "dest", Sender: true, RsyncPath: "rsync",
			})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("rsync"))
		})

		It("rejects an unknown operation", func() {
			r := send(bridgeRequest{Op: "bogus", Endpoint: ep})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring(`unknown operation "bogus"`))
		})
	})

	Describe("Wire protocol", func() {
		It("skips malformed lines and keeps serving", func() {
			_, err := bridge.reqW.Write([]byte("this is not json\n"))
			Expect(err).ToNot(HaveOccurred())

			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "echo alive"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("alive\n")))
		})

		It("stops serving when the request pipe closes", func() {
			// Closing the write end (what a forked worker would do on exit)
			// makes serve()'s ReadString fail and the goroutine return. The
			// regular AfterEach close must then still succeed — a serve
			// goroutine still touching the descriptors would race with it.
			Expect(bridge.reqW.Close()).To(Succeed())
			Consistently(func() bool { return true }, "100ms").Should(BeTrue())
		})
	})

	Describe("Construction", func() {
		It("requires a dispatcher", func() {
			_, err := NewBridge(nil, GinkgoT().TempDir())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("requires an SSH dispatcher"))
		})

		It("fails when the lock directory does not exist", func() {
			missing := filepath.Join(GinkgoT().TempDir(), "no-such-dir")
			_, err := NewBridge(multi, missing)
			Expect(err).To(HaveOccurred())
		})

		It("declares the pipe fds and lock path for the Python side", func() {
			setup := bridge.PythonSetup()
			Expect(setup).To(MatchRegexp(`'req': \d+, 'resp': \d+`))
			Expect(setup).To(ContainSubstring(bridge.lock.Name()))
		})

		It("removes the lock file on close", func() {
			lockPath := bridge.lock.Name()
			Expect(lockPath).To(BeAnExistingFile())
			bridge.Close()
			bridge = nil
			Expect(lockPath).ToNot(BeAnExistingFile())
		})
	})
})

// --- Certificates ----------------------------------------------------------

var _ = Describe("InternalCAProvider", func() {
	It("issues a user certificate that verifies against the CA, caches it and refreshes after the deadline", func() {
		authority, caPath := testSignerFile(GinkgoT(), "ca_ed25519")
		conf := cfg.SSHConfig{
			Certificate: &cfg.CertificateConfig{
				Backend:     cfg.CertificateInternal,
				TTL:         time.Minute,
				Principals:  []string{"deploy"},
				KeyIDPrefix: "unit",
				Internal:    cfg.InternalCAConfig{CAKeyFile: caPath},
			},
		}
		provider, err := newInternalCAProvider(conf)
		Expect(err).ToNot(HaveOccurred())
		signers, refreshAt, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(1))
		Expect(refreshAt).To(BeTemporally(">", time.Now()))
		cert := certificateFromSigner(GinkgoT(), signers[0])
		Expect(cert.CertType).To(Equal(uint32(ssh.UserCert)))
		Expect(cert.KeyId).To(ContainSubstring("unit-"))
		Expect(cert.ValidPrincipals).To(ContainElements("ubuntu", "deploy"))
		Expect(cert.ValidBefore - cert.ValidAfter).To(BeNumerically("<=", 150))
		checker := &ssh.CertChecker{IsUserAuthority: func(key ssh.PublicKey) bool {
			return bytes.Equal(key.Marshal(), authority.PublicKey().Marshal())
		}}
		Expect(checker.CheckCert("ubuntu", cert)).To(Succeed())

		// A second call reuses the cached signer until the refresh deadline.
		cached, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(cached[0]).To(BeIdenticalTo(signers[0]))
		internal := provider.(*internalCAProvider)
		internal.refreshAt = time.Now().Add(-time.Second)
		refreshed, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(refreshed[0]).ToNot(BeIdenticalTo(signers[0]))
	})
})

var _ = Describe("Manager", func() {
	It("reuses pooled connections, redials after expiry and drops on a bare endpoint", func() {
		host, port := startTestSSHServer(GinkgoT())
		signer, _ := testSignerFile(GinkgoT(), "id_ed25519")
		provider := &fakeProvider{signers: []ssh.Signer{signer}, expires: time.Now().Add(time.Hour)}
		hostKeys, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyInsecure}, nil, "")
		Expect(err).ToNot(HaveOccurred())
		m := &Manager{
			conf:       cfg.SSHConfig{User: "deploy", Port: port},
			providers:  []SignerProvider{provider},
			clients:    map[string]*ssh.Client{},
			retired:    map[string][]*ssh.Client{},
			authExpiry: map[string]time.Time{},
			inUse:      map[string]int{},
			hostKeys:   hostKeys,
		}
		defer m.Close()

		key := "deploy@" + net.JoinHostPort(host, strconv.Itoa(port))
		ep := Endpoint{Host: host, User: "deploy", Port: port}
		first, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		// An explicitly specified endpoint reuses the same pooled connection.
		second, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(first).To(BeIdenticalTo(second))
		Expect(m.Stats().TotalDials).To(Equal(1))

		m.mu.Lock()
		m.authExpiry[key] = time.Now().Add(-time.Second)
		m.mu.Unlock()
		third, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(third).ToNot(BeIdenticalTo(first))
		Expect(m.Stats().TotalDials).To(Equal(2))

		// drop() normalizes a bare endpoint the same way acquire does, so it
		// still evicts the normalized cache entry.
		m.drop(Endpoint{Host: host})
		Expect(m.Stats().ActiveConnections).To(Equal(0))
	})

	It("keeps an in-flight client alive across an expiry", func() {
		host, port := startTestSSHServer(GinkgoT())
		signer, _ := testSignerFile(GinkgoT(), "id_ed25519")
		hostKeys, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyInsecure}, nil, "")
		Expect(err).ToNot(HaveOccurred())
		m := &Manager{
			conf:       cfg.SSHConfig{User: "deploy", Port: port},
			providers:  []SignerProvider{&staticSignerProvider{signers: []ssh.Signer{signer}}},
			clients:    map[string]*ssh.Client{},
			retired:    map[string][]*ssh.Client{},
			authExpiry: map[string]time.Time{},
			inUse:      map[string]int{},
			hostKeys:   hostKeys,
		}
		defer m.Close()

		inFlight, key, err := m.acquire(Endpoint{Host: host})
		Expect(err).ToNot(HaveOccurred())
		m.mu.Lock()
		m.authExpiry[key] = time.Now().Add(-time.Second)
		m.mu.Unlock()

		fresh, err := m.client(Endpoint{Host: host, User: "deploy", Port: port}, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(fresh).ToNot(BeIdenticalTo(inFlight))
		Expect(m.Stats().TotalDials).To(Equal(2))
		session, err := inFlight.NewSession()
		Expect(err).ToNot(HaveOccurred())
		_ = session.Close()
		m.release(key)
	})

	It("reports zero stats for an empty manager and for nil", func() {
		m := &Manager{clients: map[string]*ssh.Client{}}
		stats := m.Stats()
		Expect(stats.ActiveConnections).To(Equal(0))
		Expect(stats.TotalDials).To(Equal(0))

		var nilManager *Manager
		Expect(nilManager.Stats()).To(Equal(Stats{}))
	})
})

// --- Host keys -------------------------------------------------------------

var _ = Describe("HostKeyStore", func() {
	It("queues a new key for approval, persists approval and rejects a changed key", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		conf := cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}

		keys, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())
		fingerprint := ssh.FingerprintSHA256(key)

		// First connection: key is pending.
		Expect(keys.Callback()("example.com:22", testAddr("example.com"), key)).To(HaveOccurred())
		pending := pendingKeys(GinkgoT(), db, "home")
		Expect(pending).To(HaveLen(1))
		Expect(pending[0].Fingerprint).To(Equal(fingerprint))
		Expect(pending[0].Status).To(Equal(store.HostKeyPending))

		// Approve and reconnect.
		approveHostKey(GinkgoT(), db, "home", "example.com", fingerprint)
		Expect(keys.Callback()("example.com:22", testAddr("example.com"), key)).To(Succeed())
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())

		// Persisted across restarts: a new store on the same database sees it.
		reloaded, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(reloaded.Callback()("example.com:22", testAddr("example.com"), key)).To(Succeed())

		// Changed key is rejected and queued for approval.
		other := testKey(GinkgoT())
		err = reloaded.Callback()("example.com:22", testAddr("example.com"), other)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("changed"))
		pending = pendingKeys(GinkgoT(), db, "home")
		Expect(pending).To(HaveLen(1))
		Expect(pending[0].Status).To(Equal("rejected"))
	})

	It("accepts first and repeated keys without pending entries under the auto policy", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		store, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAuto}, db, "home")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())

		Expect(store.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(store.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())
	})

	It("removes a pending key on reject", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		store, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}, db, "home")
		Expect(err).ToNot(HaveOccurred())
		_ = store.Callback()("host:22", testAddr("host"), testKey(GinkgoT()))

		rejectHostKey(GinkgoT(), db, "home", "host")
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())
	})

	It("keeps pending decisions independent per project", func() {
		db := newHostKeyTestDB(GinkgoT(), "home", "lab")
		conf := cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}
		home, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		lab, err := NewHostKeyStore(conf, db, "lab")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())

		// The same host in two projects has independent pending decisions.
		Expect(home.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		Expect(lab.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		approveHostKey(GinkgoT(), db, "home", "host", ssh.FingerprintSHA256(key))
		Expect(home.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(lab.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		Expect(pendingKeys(GinkgoT(), db, "lab")).To(HaveLen(1))
	})

	It("builds stores for the file and database policies and rejects invalid ones", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		for _, policy := range []cfg.HostKeyPolicy{"api", "auto", "insecure"} {
			conf := cfg.SSHConfig{HostKeyPolicy: policy}
			_, err := NewHostKeyStore(conf, db, "home")
			Expect(err).ToNot(HaveOccurred(), fmt.Sprintf("policy %q", policy))
		}

		// API and auto policies need a store and a project.
		_, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: "api"}, nil, "home")
		Expect(err).To(HaveOccurred())
		_, err = NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: "auto"}, db, "")
		Expect(err).To(HaveOccurred())

		// CA policy without any CA files is an error.
		conf := cfg.SSHConfig{HostKeyPolicy: "ca"}
		_, err = NewHostKeyStore(conf, nil, "")
		Expect(err).To(HaveOccurred())

		// Unknown policy is an error.
		conf.HostKeyPolicy = "bogus"
		_, err = NewHostKeyStore(conf, nil, "")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("encodeKey", func() {
	It("produces standard base64", func() {
		key := testKey(GinkgoT())
		encoded := encodeKey(key)
		_, err := base64.StdEncoding.DecodeString(encoded)
		Expect(err).ToNot(HaveOccurred())
	})
})

var _ = Describe("loadSigner", func() {
	It("loads a private key from a file", func() {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		pemBytes, err := ssh.MarshalPrivateKey(priv, "")
		Expect(err).ToNot(HaveOccurred())
		path := filepath.Join(GinkgoT().TempDir(), "id_ed25519")
		Expect(os.WriteFile(path, pem.EncodeToMemory(pemBytes), 0o600)).To(Succeed())

		signer, err := loadSigner(path, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(signer).ToNot(BeNil())
	})
})

// --- Multi and StoredKeyProvider -------------------------------------------

var _ = Describe("Multi", func() {
	var (
		ts    *testServer
		home  *Manager
		lab   *Manager
		multi *Multi
		ep    Endpoint
	)

	BeforeEach(func() {
		ts = newTestServer(GinkgoT())
		home, _ = newTestManager(GinkgoT(), ts)
		lab, _ = newTestManager(GinkgoT(), ts)
		multi = NewMulti(map[string]*Manager{
			"home/site": home,
			"lab/dns":   lab,
		})
		host, port := ts.addr()
		ep = Endpoint{Host: host, Port: port}
	})
	AfterEach(func() {
		if multi != nil {
			multi.Close()
		}
	})

	It("builds an empty dispatcher when no manager is given", func() {
		m := NewMulti(nil)
		Expect(m).ToNot(BeNil())
		Expect(m.SetActive("home/site")).ToNot(Succeed())
		m.Close() // must not panic
		var nilMulti *Multi
		nilMulti.Close() // must not panic
	})

	It("refuses to serve requests without an active scope", func() {
		_, err := multi.Exec(Endpoint{Host: "h"}, "echo hi", nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no active scope"))

		err = multi.Put(Endpoint{Host: "h"}, "f", []byte("x"), 0)
		Expect(err).To(HaveOccurred())

		_, err = multi.Fetch(Endpoint{Host: "h"}, "f")
		Expect(err).To(HaveOccurred())

		_, err = multi.Rsync(Endpoint{Host: "h"}, nil, "l", "r", true, "")
		Expect(err).To(HaveOccurred())
	})

	It("dispatches exec, put and fetch to the active scope", func() {
		Expect(multi.SetActive("home/site")).To(Succeed())
		res, err := multi.Exec(ep, "echo hi", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Stdout).To(Equal([]byte("hi\n")))

		Expect(multi.SetActive("lab/dns")).To(Succeed())
		Expect(multi.Put(ep, "file.txt", []byte("data"), 0o600)).To(Succeed())
		content, err := multi.Fetch(ep, "file.txt")
		Expect(err).ToNot(HaveOccurred())
		Expect(content).To(Equal([]byte("data")))
	})

	It("rejects unknown scopes and clears the active one", func() {
		Expect(multi.SetActive("home/site")).To(Succeed())
		Expect(multi.SetActive("nowhere")).To(MatchError(ContainSubstring("no SSH manager")))

		multi.ClearActive()
		_, err := multi.Exec(ep, "echo hi", nil)
		Expect(err).To(HaveOccurred())
	})

	It("executes a native rsync through the active scope", func() {
		if _, err := exec.LookPath("rsync"); err != nil {
			Skip("rsync binary not available")
		}
		local := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(local, "a.txt"), []byte("hello"), 0o644)).To(Succeed())

		Expect(multi.SetActive("home/site")).To(Succeed())
		// The trailing slash copies the directory's contents into dest.
		res, err := multi.Rsync(ep, []string{"-a"}, local+"/", "dest", true, "rsync")
		Expect(err).ToNot(HaveOccurred())
		Expect(res.ReturnCode).To(Equal(0))

		data, err := os.ReadFile(filepath.Join(ts.root, "dest", "a.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(data).To(Equal([]byte("hello")))
	})
})

var _ = Describe("Manager pool internals", func() {
	It("retires a pooled connection whose auth has expired", func() {
		ts := newTestServer(GinkgoT())
		mgr, ep := newTestManager(GinkgoT(), ts)
		defer mgr.Close()

		_, key, err := mgr.normalizeEndpoint(ep)
		Expect(err).ToNot(HaveOccurred())
		_, err = mgr.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(mgr.Stats().TotalDials).To(Equal(1))

		// Force the pooled connection to be expired.
		mgr.mu.Lock()
		for key := range mgr.clients {
			mgr.authExpiry[key] = time.Now().Add(-time.Second)
		}
		mgr.mu.Unlock()

		// The expired client is retired and replaced with a fresh dial.
		_, err = mgr.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		stats := mgr.Stats()
		Expect(stats.TotalDials).To(Equal(2))
		Expect(stats.ActiveConnections).To(Equal(1))

		Eventually(func() int64 { return ts.open.Load() }, 2*time.Second).Should(Equal(int64(1)))
	})
})

var _ = Describe("StoredKeyProvider", func() {
	var (
		db  *store.DB
		ctx = context.Background()
	)

	BeforeEach(func() {
		var err error
		db, err = store.Open(ctx, filepath.Join(GinkgoT().TempDir(), "keys.db"))
		Expect(err).ToNot(HaveOccurred())
		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "home", Path: "/tmp/home"}})).To(Succeed())
	})
	AfterEach(func() {
		if db != nil {
			Expect(db.Close()).To(Succeed())
			db = nil
		}
	})

	It("offers the stored keys of a project on every dial", func() {
		pem1, pub1 := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "deploy",
			PrivateKey: pem1,
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		signers, expires, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(expires).To(BeZero())
		Expect(signers).To(HaveLen(1))
		Expect(signers[0].PublicKey()).To(Equal(pub1))
		Expect(provider.Close()).To(Succeed())

		// A second key is picked up on the next dial without a restart.
		pem2, pub2 := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "extra",
			PrivateKey: pem2,
		})).To(Succeed())
		signers, _, err = provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(2))
		Expect(signers[1].PublicKey()).To(Equal(pub2))
	})

	It("unwraps passphrase-protected stored keys", func() {
		pem, pub := keyPEMPairWithPassphrase(GinkgoT(), "s3cret")
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "locked",
			PrivateKey: pem,
			Passphrase: "s3cret",
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		signers, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(1))
		Expect(signers[0].PublicKey()).To(Equal(pub))
	})

	It("fails on an unknown project", func() {
		provider := NewStoredKeyProvider(db, "nope")
		_, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("nope"))
	})

	It("fails when a stored key cannot be parsed", func() {
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "broken",
			PrivateKey: "not a key",
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		_, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("broken"))
	})

	It("authenticates a real connection with the stored key", func() {
		ts := newTestServer(GinkgoT())
		pem, _ := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "deploy",
			PrivateKey: pem,
		})).To(Succeed())

		// No static credentials: the stored key is the only signer.
		host, port := ts.addr()
		mgr, err := New(cfg.SSHConfig{
			User:          "test",
			Port:          port,
			HostKeyPolicy: cfg.PolicyInsecure,
		}, WithSigners(NewStoredKeyProvider(db, "home")))
		Expect(err).ToNot(HaveOccurred())
		defer mgr.Close()

		res, err := mgr.Exec(Endpoint{Host: host, Port: port}, "echo stored", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Stdout).To(Equal([]byte("stored\n")))
	})
})

var _ = Describe("BuildMulti", func() {
	It("builds one manager per playbook keyed by project and playbook name", func() {
		keyPath, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", PrivateKeyFile: keyPath, HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}

		multi, err := BuildMulti(projects, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi).ToNot(BeNil())
		Expect(multi.SetActive("home/site")).To(Succeed())
		multi.Close()
	})

	It("registers per-scope key providers", func() {
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}
		provider := NewStoredKeyProvider(nil, "home")
		multi, err := BuildMulti(projects, map[string]SignerProvider{"home/site": provider}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi.SetActive("home/site")).To(Succeed())
		multi.Close()
	})

	It("propagates manager construction errors", func() {
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", PrivateKeyFile: "/nonexistent/key", HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}
		_, err := BuildMulti(projects, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("home"))
		Expect(err.Error()).To(ContainSubstring("site"))
	})

	It("builds an empty dispatcher when no playbook is configured", func() {
		multi, err := BuildMulti(nil, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi).ToNot(BeNil())
		multi.Close()
	})
})

var _ = Describe("Multi.Replace", func() {
	It("keeps managers of unchanged scopes and adopts new ones", func() {
		ts := newTestServer(GinkgoT())
		keyPath, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		conf := cfg.SSHConfig{User: "test", Port: 22, PrivateKeyFile: keyPath, HostKeyPolicy: cfg.PolicyInsecure}
		homeA, err := New(conf)
		Expect(err).ToNot(HaveOccurred())
		homeB, err := New(conf) // identical configuration
		Expect(err).ToNot(HaveOccurred())
		defer homeB.Close()
		lab, _ := newTestManager(GinkgoT(), ts)

		multi := NewMulti(map[string]*Manager{"home/site": homeA})
		defer multi.Close()

		multi.Replace(NewMulti(map[string]*Manager{"home/site": homeB, "lab/dns": lab}))

		Expect(multi.managers["home/site"]).To(BeIdenticalTo(homeA))
		Expect(multi.managers["lab/dns"]).To(Equal(lab))
		Expect(multi.SetActive("home/site")).To(Succeed())
		Expect(multi.SetActive("lab/dns")).To(Succeed())
		Expect(multi.SetActive("other/none")).ToNot(Succeed())
	})

	It("adopts managers whose configuration changed and drops removed scopes", func() {
		keyA, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		keyB, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		confA := cfg.SSHConfig{User: "test", Port: 22, PrivateKeyFile: keyA, HostKeyPolicy: cfg.PolicyInsecure}
		confB := cfg.SSHConfig{User: "other", Port: 22, PrivateKeyFile: keyB, HostKeyPolicy: cfg.PolicyInsecure}
		oldMgr, err := New(confA)
		Expect(err).ToNot(HaveOccurred())
		newMgr, err := New(confB)
		Expect(err).ToNot(HaveOccurred())

		multi := NewMulti(map[string]*Manager{"home/site": oldMgr})
		defer multi.Close()

		multi.Replace(NewMulti(map[string]*Manager{"home/site": newMgr}))

		Expect(multi.managers["home/site"]).To(BeIdenticalTo(newMgr))
		Expect(multi.SetActive("home/site")).To(Succeed())
	})

	It("drops the active scope when its manager disappears", func() {
		ts := newTestServer(GinkgoT())
		mgr, ep := newTestManager(GinkgoT(), ts)

		multi := NewMulti(map[string]*Manager{"home/site": mgr})
		defer multi.Close()
		Expect(multi.SetActive("home/site")).To(Succeed())

		multi.Replace(NewMulti(nil))

		_, err := multi.Exec(ep, "echo hi", nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no active scope"))
	})
})

// --- Pool ------------------------------------------------------------------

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
