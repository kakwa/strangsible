// Package ssh owns long-lived SSH connections on behalf of the embedded
// Ansible interpreter. Connections are created lazily and reused across tasks.
package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gokrazy/rsync/rsyncclient"
	"github.com/kakwa/strangsible/config"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const timeout = 30 * time.Second

// Endpoint identifies a remote host.
type Endpoint struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
}

// ExecResult is the result of a remote command.
type ExecResult struct {
	ReturnCode int    `json:"return_code"`
	Stdout     []byte `json:"stdout"`
	Stderr     []byte `json:"stderr"`
}

// RsyncResult is the outcome of a native rsync transfer over SSH. The
// transfer is performed entirely by the Go process; only these summary fields
// cross the bridge back to Ansible.
type RsyncResult struct {
	ReturnCode int    `json:"return_code"`
	Stderr     []byte `json:"stderr"`
	Changed    bool   `json:"changed"`
	// Files is the number of files whose contents changed (created plus
	// modified); Deletions is kept as an alias of FilesDeleted.
	Files            int64  `json:"files"`
	Deletions        int64  `json:"deletions"`
	FilesCreated     int64  `json:"files_created"`
	FilesDeleted     int64  `json:"files_deleted"`
	FilesModified    int64  `json:"files_modified"`
	MetadataModified int64  `json:"metadata_modified"`
	Summary          string `json:"summary"`
}

// ManagerOption customizes a manager once its static credentials are
// resolved.
type ManagerOption func(*Manager)

// WithSigners registers an additional signer provider consulted on every
// dial, alongside the manager's static or certificate credentials. Providers
// are typically the per-project key stores in the database; the lack of
// static credentials then only matters at dial time.
func WithSigners(provider SignerProvider) ManagerOption {
	return func(m *Manager) {
		m.providers = append(m.providers, provider)
	}
}

// WithHostKeys sets the database and project scope used for host-key
// trust decisions. Every manager of the same project shares the stored
// decisions, regardless of playbook.
func WithHostKeys(st HostKeyDB, project string) ManagerOption {
	return func(m *Manager) {
		m.hostKeyDB = st
		m.hostKeyProject = project
	}
}

// Manager is a pool of persistent SSH clients.
type Manager struct {
	conf      cfg.SSHConfig
	provider  SignerProvider
	providers []SignerProvider
	password  string
	hostKeys  *HostKeyStore

	hostKeyDB      HostKeyDB
	hostKeyProject string

	mu         sync.Mutex
	dialMu     sync.Mutex
	clients    map[string]*ssh.Client
	retired    map[string][]*ssh.Client
	authExpiry map[string]time.Time
	inUse      map[string]int
	dials      int
}

// Stats describes the current state of the connection pool.
type Stats struct {
	ActiveConnections int `json:"active_connections"`
	TotalDials        int `json:"total_dials"`
}

// New builds a manager for one playbook's SSH configuration. A manager may
// be built without any static credentials: authentication can be supplied
// per dial by a provider registered with WithSigners (e.g. the
// per-project key store in the database), in which case the lack of
// credentials only matters at dial time.
func New(conf cfg.SSHConfig, opts ...ManagerOption) (*Manager, error) {
	m := &Manager{
		conf:       conf,
		password:   conf.Password,
		clients:    map[string]*ssh.Client{},
		retired:    map[string][]*ssh.Client{},
		authExpiry: map[string]time.Time{},
		inUse:      map[string]int{},
	}
	for _, opt := range opts {
		opt(m)
	}

	// Static credentials are only used when certificate issuance is not
	// configured. With a certificate backend the private key is the subject
	// key for the freshly issued certificate, and static <key>-cert.pub files
	// or agent signers would otherwise allow long-lived authentication.
	var static []ssh.Signer
	if conf.Certificate == nil {
		if conf.PrivateKeyFile != "" {
			signer, err := loadSigner(conf.PrivateKeyFile, conf.PrivateKeyPassphrase)
			if err != nil {
				return nil, err
			}
			static = append(static, signer)
		}

		if conf.UseAgent {
			sock := os.Getenv("SSH_AUTH_SOCK")
			if sock == "" {
				return nil, errors.New("ssh use_agent is enabled but SSH_AUTH_SOCK is unset")
			}
			//nolint:gosec // G704: sock is the operator's own SSH_AUTH_SOCK socket
			conn, err := net.Dial("unix", sock)
			if err != nil {
				return nil, fmt.Errorf("connect to SSH agent: %w", err)
			}
			signers, err := agent.NewClient(conn).Signers()
			if err != nil {
				return nil, fmt.Errorf("list SSH agent keys: %w", err)
			}
			static = append(static, signers...)
		}
	}

	provider, err := newSignerProvider(conf, static)
	if err != nil {
		return nil, err
	}
	m.provider = provider

	hostKeys, err := NewHostKeyStore(conf, m.hostKeyDB, m.hostKeyProject)
	if err != nil {
		_ = provider.Close()
		return nil, err
	}
	m.hostKeys = hostKeys

	return m, nil
}

// Stats returns pool counters, useful for confirming connections are reused.
func (m *Manager) Stats() Stats {
	if m == nil {
		return Stats{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return Stats{ActiveConnections: len(m.clients), TotalDials: m.dials}
}

func loadPrivateKey(path, passphrase string) (ssh.Signer, error) {
	//nolint:gosec // G304: the private key path is operator configuration
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read private key %q: %w", path, err)
	}
	var signer ssh.Signer
	if passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey(data)
	}
	if err != nil {
		return nil, fmt.Errorf("parse private key %q: %w", path, err)
	}
	return signer, nil
}

func loadSigner(path, passphrase string) (ssh.Signer, error) {
	signer, err := loadPrivateKey(path, passphrase)
	if err != nil {
		return nil, err
	}

	// If an OpenSSH user certificate accompanies the key, wrap the signer.
	certPath := path + "-cert.pub"
	//nolint:gosec // G304: certPath is the configured key file plus "-cert.pub"
	if certData, certErr := os.ReadFile(certPath); certErr == nil {
		key, _, _, _, parseErr := ssh.ParseAuthorizedKey(certData)
		if parseErr != nil {
			return nil, fmt.Errorf("parse SSH certificate %q: %w", certPath, parseErr)
		}
		cert, ok := key.(*ssh.Certificate)
		if !ok {
			return nil, fmt.Errorf("%q is not an SSH certificate", certPath)
		}
		signer, err = ssh.NewCertSigner(cert, signer)
		if err != nil {
			return nil, fmt.Errorf("create certificate signer: %w", err)
		}
	}

	return signer, nil
}

// normalizeEndpoint applies the configured user and port defaults and returns
// the cache key used by both client() and drop().
func (m *Manager) normalizeEndpoint(ep Endpoint) (Endpoint, string, error) {
	if ep.Host == "" {
		return ep, "", errors.New("ssh: empty host")
	}
	if ep.User == "" {
		ep.User = m.conf.User
	}
	if ep.User == "" {
		return ep, "", errors.New("ssh: empty user")
	}
	if ep.Port == 0 {
		ep.Port = m.conf.Port
	}
	addr := net.JoinHostPort(ep.Host, strconv.Itoa(ep.Port))
	return ep, ep.User + "@" + addr, nil
}

// liveClient returns a pooled client that can be used for new work. An
// expired or explicitly dropped client is retired: closed immediately if
// idle, otherwise kept alive until its last in-flight task releases it.
func (m *Manager) liveClient(key string) (*ssh.Client, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	client, ok := m.clients[key]
	if !ok {
		return nil, false
	}
	if expires, expiring := m.authExpiry[key]; expiring && !time.Now().Before(expires) {
		m.retireLocked(key)
		return nil, false
	}
	return client, true
}

// retireLocked moves the active client aside so a fresh one can be dialed
// while older tasks finish. The caller must hold m.mu.
func (m *Manager) retireLocked(key string) {
	if client, ok := m.clients[key]; ok {
		m.retired[key] = append(m.retired[key], client)
		delete(m.clients, key)
	}
	delete(m.authExpiry, key)
	if m.inUse[key] == 0 {
		m.closeRetiredLocked(key)
	}
}

func (m *Manager) closeRetiredLocked(key string) {
	for _, client := range m.retired[key] {
		_ = client.Close()
	}
	delete(m.retired, key)
}

// acquire pins a pooled client for the duration of one operation so an
// expiring certificate cannot close a connection under an active task.
func (m *Manager) acquire(ep Endpoint) (*ssh.Client, string, error) {
	ep, key, err := m.normalizeEndpoint(ep)
	if err != nil {
		return nil, "", err
	}
	client, err := m.client(ep)
	if err != nil {
		return nil, "", err
	}
	m.mu.Lock()
	current, ok := m.clients[key]
	retry := !ok || current != client
	if !retry {
		m.inUse[key]++
	}
	m.mu.Unlock()
	if retry {
		return m.acquire(ep)
	}
	return client, key, nil
}

func (m *Manager) release(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inUse[key]--
	if m.inUse[key] > 0 {
		return
	}
	delete(m.inUse, key)
	m.closeRetiredLocked(key)
}

func (m *Manager) client(ep Endpoint) (*ssh.Client, error) {
	ep, key, err := m.normalizeEndpoint(ep)
	if err != nil {
		return nil, err
	}
	if client, ok := m.liveClient(key); ok {
		return client, nil
	}

	// Serialize issuance and dialing so concurrent tasks do not each open a
	// connection or ask the CA to sign the same certificate.
	m.dialMu.Lock()
	defer m.dialMu.Unlock()
	if client, ok := m.liveClient(key); ok {
		return client, nil
	}

	signers, expires, err := m.provider.Signers(ep)
	if err != nil {
		return nil, err
	}
	// Additional providers (e.g. the per-project key store) are consulted
	// on every dial, so keys registered in the database take effect on the
	// next connection without a restart.
	for _, extra := range m.providers {
		extraSigners, extraExpiry, err := extra.Signers(ep)
		if err != nil {
			return nil, err
		}
		signers = append(signers, extraSigners...)
		if !extraExpiry.IsZero() && (expires.IsZero() || extraExpiry.Before(expires)) {
			expires = extraExpiry
		}
	}
	auth := []ssh.AuthMethod{}
	if len(signers) > 0 {
		auth = append(auth, ssh.PublicKeys(signers...))
	}
	if m.password != "" {
		auth = append(auth, ssh.Password(m.password))
	}

	addr := net.JoinHostPort(ep.Host, strconv.Itoa(ep.Port))
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            ep.User,
		Auth:            auth,
		HostKeyCallback: m.hostKeys.Callback(),
		Timeout:         timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s: %w", key, err)
	}

	m.mu.Lock()
	m.clients[key] = client
	if expires.IsZero() {
		delete(m.authExpiry, key)
	} else {
		m.authExpiry[key] = expires
	}
	m.dials++
	m.mu.Unlock()
	return client, nil
}

func (m *Manager) withClient(ep Endpoint, fn func(*ssh.Client) error) error {
	client, key, err := m.acquire(ep)
	if err != nil {
		return err
	}
	defer m.release(key)
	return fn(client)
}

// Exec runs a command over a reused SSH connection.
func (m *Manager) Exec(ep Endpoint, command string, stdin []byte) (ExecResult, error) {
	var result ExecResult
	err := m.withClient(ep, func(client *ssh.Client) error {
		session, err := client.NewSession()
		if err != nil {
			m.drop(ep)
			return fmt.Errorf("ssh session: %w", err)
		}
		defer session.Close() //nolint:errcheck // best-effort cleanup of the session

		var stdout, stderr bytes.Buffer
		session.Stdout = &stdout
		session.Stderr = &stderr
		session.Stdin = bytes.NewReader(stdin)

		err = session.Run(command)
		result = ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
		if err == nil {
			return nil
		}

		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			result.ReturnCode = exitErr.ExitStatus()
			return nil
		}
		m.drop(ep)
		return fmt.Errorf("ssh exec: %w", err)
	})
	return result, err
}

// Rsync performs a native rsync transfer over a reused SSH connection, using
// the gokrazy/rsync client locally and the system rsync on the remote host.
//
// sender selects the direction: true means the local side is the sender (push,
// localPath is the source and remotePath the destination); false means the
// local side is the receiver (pull, localPath is the destination and remotePath
// the source). args are the rsync flags (already validated against the gokrazy
// option table). rsyncPath is the remote rsync invocation (for example
// "sudo rsync"); it defaults to "rsync".
//
// On a push, the remote receiver only reports deletions when it runs
// verbosely: pass "-v" in args to populate FilesDeleted.
func (m *Manager) Rsync(ep Endpoint, args []string, localPath, remotePath string, sender bool, rsyncPath string) (RsyncResult, error) {
	var result RsyncResult
	err := m.withClient(ep, func(client *ssh.Client) error {
		session, err := client.NewSession()
		if err != nil {
			m.drop(ep)
			return fmt.Errorf("ssh session: %w", err)
		}
		defer session.Close() //nolint:errcheck // best-effort cleanup of the session

		// The remote rsync's stderr carries its errors. Its "deleting" lines
		// are not written there: the remote-shell server multiplexes them back
		// to the client, where the Go client logs them to its own stderr
		// (localStderr). See countDeletions.
		remoteStderr := &bytes.Buffer{}
		localStderr := &bytes.Buffer{}
		session.Stderr = remoteStderr

		stdinPipe, err := session.StdinPipe()
		if err != nil {
			m.drop(ep)
			return fmt.Errorf("ssh stdin: %w", err)
		}
		stdoutPipe, err := session.StdoutPipe()
		if err != nil {
			m.drop(ep)
			return fmt.Errorf("ssh stdout: %w", err)
		}
		conn := &sessionConn{stdin: stdinPipe, stdout: stdoutPipe}

		opts := []rsyncclient.Option{
			rsyncclient.WithStderr(writeOnlyCloser{localStderr}),
			// strangsible is a long-lived process and the fork's landlock
			// ratchet is one-way: applying it here would permanently
			// restrict every later file access in the process, so opt out.
			rsyncclient.DontRestrict(),
		}
		if sender {
			opts = append(opts, rsyncclient.WithSender())
		}
		rsyncClient, err := rsyncclient.New(args, opts...)
		if err != nil {
			return fmt.Errorf("rsync client: %w", err)
		}

		// ServerCommandOptions emits the server-side flags plus the path on the
		// remote side; Run streams the local path.
		remoteFields := strings.Fields(rsyncPath)
		if len(remoteFields) == 0 {
			remoteFields = []string{"rsync"}
		}
		remoteCmd := strings.Join(append(remoteFields, rsyncClient.ServerCommandOptions(remotePath)...), " ")

		if err := session.Start(remoteCmd); err != nil {
			m.drop(ep)
			return fmt.Errorf("ssh start rsync: %w", err)
		}

		res, err := rsyncClient.Run(context.Background(), conn, []string{localPath})
		_ = stdinPipe.Close() //nolint:errcheck // signal EOF to the remote rsync
		waitErr := session.Wait()

		if err != nil {
			m.drop(ep)
			return fmt.Errorf("rsync: %w: %s", err, stderrTail(append(remoteStderr.Bytes(), localStderr.Bytes()...)))
		}

		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			result.ReturnCode = exitErr.ExitStatus()
		} else if waitErr != nil {
			m.drop(ep)
			return fmt.Errorf("rsync wait: %w", waitErr)
		}

		// The receiver-side counters are populated when this process runs
		// the receiver (a pull). On a push the receiver is the remote system
		// rsync, whose counters are not part of the protocol: only deletions
		// can be recovered, from the "deleting" lines the remote receiver
		// multiplexes back to the client (see countDeletions). Push
		// creations and modifications therefore leave the counters at zero;
		// do not infer "changed" from the sender byte counts, which are
		// non-zero even for a no-op sync.
		var created, deleted, modified, metadata int64
		if res.Stats != nil {
			created = res.Stats.FilesCreated
			deleted = res.Stats.FilesDeleted
			modified = res.Stats.FilesModified
			metadata = res.Stats.MetadataModified
		}
		if sender && deleted == 0 {
			deleted = countDeletions(localStderr.String())
		}

		result.FilesCreated = created
		result.FilesDeleted = deleted
		result.FilesModified = modified
		result.MetadataModified = metadata
		result.Files = created + modified
		result.Deletions = deleted
		result.Changed = created > 0 || deleted > 0 || modified > 0 || metadata > 0
		result.Summary = fmt.Sprintf(
			"+add %d files -removed %d files ~modified %d files ~perms %d files",
			created, deleted, modified, metadata,
		)
		// Keep the raw diagnostics separate from Summary; the Ansible action
		// plugin combines both in the task output.
		result.Stderr = append(append([]byte{}, remoteStderr.Bytes()...), localStderr.Bytes()...)
		return nil
	})
	return result, err
}

// sessionConn adapts an SSH session's stdin/stdout pipes to the
// io.ReadWriteCloser the gokrazy/rsync client streams over.
type sessionConn struct {
	stdin  io.WriteCloser
	stdout io.Reader
}

func (c *sessionConn) Read(p []byte) (int, error) { return c.stdout.Read(p) }

func (c *sessionConn) Write(p []byte) (int, error) { return c.stdin.Write(p) }

// Close signals EOF to the remote by closing the write side; the read side is
// released by the session.
func (c *sessionConn) Close() error { return c.stdin.Close() }

// writeOnlyCloser lets a bytes.Buffer satisfy the io.WriteCloser the gokrazy
// rsync client expects for local stderr.
type writeOnlyCloser struct{ io.Writer }

func (w writeOnlyCloser) Close() error { return nil }

// countDeletions counts rsync "deleting" lines in the remote stderr.
// countDeletions counts the remote receiver's "deleting" log lines. On a push
// the remote-shell server multiplexes those lines back to the client (they
// never reach the remote process's stderr), and the rsync client logs them to
// its stderr with an "info: " prefix, e.g.
//
//	2026-12-08 04:17:33 wire.go:85: info: deleting old.txt
//
// The bare prefix is matched too, in case the line arrives unadorned.
func countDeletions(stderr string) int64 {
	var n int64
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "deleting ") ||
			strings.Contains(line, "info: deleting ") {
			n++
		}
	}
	return n
}

// stderrTail returns the last 4 KiB of a byte slice for error messages.
func stderrTail(b []byte) string {
	if len(b) <= 4096 {
		return strings.TrimSpace(string(b))
	}
	return strings.TrimSpace(string(b[len(b)-4096:]))
}

// Put writes a local file to the remote host over SFTP.
func (m *Manager) Put(ep Endpoint, remotePath string, content []byte, mode uint32) error {
	return m.withClient(ep, func(client *ssh.Client) error {
		sftpClient, err := sftp.NewClient(client)
		if err != nil {
			return err
		}
		defer sftpClient.Close() //nolint:errcheck // best-effort cleanup of the SFTP client

		file, err := sftpClient.Create(remotePath)
		if err != nil {
			return fmt.Errorf("sftp create %q: %w", remotePath, err)
		}
		if _, err := file.Write(content); err != nil {
			file.Close() //nolint:errcheck,gosec // best-effort cleanup on the error path
			return fmt.Errorf("sftp write %q: %w", remotePath, err)
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("sftp close %q: %w", remotePath, err)
		}
		if mode != 0 {
			if err := sftpClient.Chmod(remotePath, os.FileMode(mode)); err != nil {
				return fmt.Errorf("sftp chmod %q: %w", remotePath, err)
			}
		}
		return nil
	})
}

// Fetch reads a remote file over SFTP.
func (m *Manager) Fetch(ep Endpoint, remotePath string) ([]byte, error) {
	var content []byte
	err := m.withClient(ep, func(client *ssh.Client) error {
		sftpClient, err := sftp.NewClient(client)
		if err != nil {
			return err
		}
		defer sftpClient.Close() //nolint:errcheck // best-effort cleanup of the SFTP client

		file, err := sftpClient.Open(remotePath)
		if err != nil {
			return fmt.Errorf("sftp open %q: %w", remotePath, err)
		}
		defer file.Close() //nolint:errcheck // best-effort cleanup of the SFTP file

		var buf bytes.Buffer
		if _, err := buf.ReadFrom(file); err != nil {
			return fmt.Errorf("sftp read %q: %w", remotePath, err)
		}
		content = buf.Bytes()
		return nil
	})
	return content, err
}

func (m *Manager) drop(ep Endpoint) {
	_, key, err := m.normalizeEndpoint(ep)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retireLocked(key)
}

// Close closes all pooled connections and releases provider resources.
func (m *Manager) Close() {
	m.mu.Lock()
	for key, client := range m.clients {
		_ = client.Close()
		delete(m.clients, key)
		delete(m.authExpiry, key)
	}
	for key := range m.retired {
		m.closeRetiredLocked(key)
	}
	m.mu.Unlock()
	if m.provider != nil {
		_ = m.provider.Close()
	}
	for _, p := range m.providers {
		_ = p.Close()
	}
}
