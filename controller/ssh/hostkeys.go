package ssh

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Sentinel errors for host key trust decisions; callers (the API) map them
// to HTTP statuses with errors.Is.
var (
	// ErrNoPendingKey is returned when approving or rejecting a host that
	// has no pending key.
	ErrNoPendingKey = errors.New("no pending host key")
	// ErrFingerprintMismatch is returned when the given fingerprint does not
	// match the pending key.
	ErrFingerprintMismatch = errors.New("fingerprint mismatch")
)

// HostKeyDB is the part of the store used by HostKeyStore. *store.DB (and
// therefore the full store.Store interface) implements it; the narrow type
// keeps the SSH package independent of unrelated store methods.
type HostKeyDB interface {
	ProjectID(ctx context.Context, name string) (uint64, error)
	ListHostKeys(ctx context.Context, projectID uint64) ([]store.HostKeyRecord, error)
	SaveHostKey(ctx context.Context, key store.HostKeyRecord) error
	ApproveHostKey(ctx context.Context, projectID uint64, host, fingerprint string) error
	RejectHostKey(ctx context.Context, projectID uint64, host string) error
}

// HostKey describes a key seen for a host. Host keys are stored per
// project: every playbook of the project shares the same trust
// decisions.
type HostKey struct {
	Host        string    `json:"host"`
	Fingerprint string    `json:"fingerprint"`
	PublicKey   string    `json:"public_key"`
	Status      string    `json:"status"`
	FirstSeen   time.Time `json:"first_seen"`
}

// HostKeyStore persists host key trust decisions in the database and builds
// SSH callbacks. Keys are scoped to one project: every playbook of that
// project shares the same trust decisions.
type HostKeyStore struct {
	policy   cfg.HostKeyPolicy
	conf     cfg.SSHConfig
	st       HostKeyDB
	project  string
	caKeys   []ssh.PublicKey
	callback ssh.HostKeyCallback
}

// NewHostKeyStore creates a store from configuration. st and project are
// required for the api and auto policies, which persist their decisions;
// file-based policies do not use them.
func NewHostKeyStore(conf cfg.SSHConfig, st HostKeyDB, project string) (*HostKeyStore, error) {
	policy := conf.HostKeyPolicy
	if policy == "" {
		policy = cfg.PolicyAPI
	}

	s := &HostKeyStore{
		policy:  policy,
		conf:    conf,
		st:      st,
		project: project,
	}

	switch policy {
	case cfg.PolicyKnownHosts:
		cb, err := knownhosts.New(conf.KnownHostsFile)
		if err != nil {
			return nil, fmt.Errorf("load known_hosts %q: %w", conf.KnownHostsFile, err)
		}
		s.callback = cb
	case cfg.PolicyCA:
		for _, path := range conf.CAFiles {
			//nolint:gosec // path comes from the operator's ca_files configuration
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read CA file %q: %w", path, err)
			}
			key, _, _, _, err := ssh.ParseAuthorizedKey(data)
			if err != nil {
				return nil, fmt.Errorf("parse CA file %q: %w", path, err)
			}
			s.caKeys = append(s.caKeys, key)
		}
		if len(s.caKeys) == 0 {
			return nil, errors.New("host_key_policy ca requires at least one ca_files entry")
		}
		checker := &ssh.CertChecker{
			IsHostAuthority: func(auth ssh.PublicKey, _ string) bool {
				for _, ca := range s.caKeys {
					if bytes.Equal(auth.Marshal(), ca.Marshal()) {
						return true
					}
				}
				return false
			},
		}
		s.callback = checker.CheckHostKey
	case cfg.PolicyAPI, cfg.PolicyAuto:
		if st == nil {
			return nil, errors.New("host_key_policy api/auto requires a database store")
		}
		if project == "" {
			return nil, errors.New("host_key_policy api/auto requires a project")
		}
		s.callback = s.verify
	case cfg.PolicyInsecure:
		//nolint:gosec // deliberate: the insecure policy is an explicit operator opt-in
		s.callback = ssh.InsecureIgnoreHostKey()
	default:
		return nil, fmt.Errorf("unknown host_key_policy %q", policy)
	}

	return s, nil
}

// Callback returns the ssh.HostKeyCallback for this store.
func (s *HostKeyStore) Callback() ssh.HostKeyCallback {
	return s.callback
}

// projectID resolves the project row lazily. Workers can start before
// the master's startup sync has inserted the row, so this cannot be cached at
// construction time.
func (s *HostKeyStore) projectID() (uint64, error) {
	if s.st == nil {
		return 0, errors.New("host key store has no database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := s.st.ProjectID(ctx, s.project)
	if err != nil {
		return 0, fmt.Errorf("resolve project %q: %w", s.project, err)
	}
	return id, nil
}

func (s *HostKeyStore) verify(host string, _ net.Addr, key ssh.PublicKey) error {
	host = stripPort(host)
	fingerprint := ssh.FingerprintSHA256(key)
	record := store.HostKeyRecord{
		Host:        host,
		Fingerprint: fingerprint,
		PublicKey:   string(ssh.MarshalAuthorizedKey(key)),
		Status:      store.HostKeyApproved,
	}

	id, err := s.projectID()
	if err != nil {
		return err
	}
	record.ProjectID = id

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	keys, err := s.st.ListHostKeys(ctx, id)
	if err != nil {
		return fmt.Errorf("list host keys: %w", err)
	}
	var known *store.HostKeyRecord
	for i := range keys {
		if keys[i].Host == host {
			known = &keys[i]
			break
		}
	}

	if known == nil {
		if s.policy == cfg.PolicyAPI {
			record.Status = store.HostKeyPending
			if err := s.st.SaveHostKey(ctx, record); err != nil {
				return err
			}
			return fmt.Errorf("host key %s for %s is pending approval", fingerprint, host)
		}
		if err := s.st.SaveHostKey(ctx, record); err != nil {
			return err
		}
		return nil
	}

	record.FirstSeen = known.FirstSeen
	if known.Fingerprint != fingerprint {
		err := fmt.Errorf("host key for %s changed: expected %s, got %s", host, known.Fingerprint, fingerprint)
		if s.policy == cfg.PolicyAPI {
			// Store the newly seen key as rejected so it can be approved from
			// the API/UI without waiting for another connection attempt.
			record.Status = store.HostKeyRejected
			if err := s.st.SaveHostKey(ctx, record); err != nil {
				return err
			}
		}
		return err
	}

	if known.Status != store.HostKeyApproved {
		// Keep the outstanding decision, but refresh the stored record.
		record.Status = known.Status
		if err := s.st.SaveHostKey(ctx, record); err != nil {
			return err
		}
		return fmt.Errorf("host key %s for %s is pending approval", fingerprint, host)
	}
	return nil
}

// Pending lists host keys waiting for a decision in this project.
func (s *HostKeyStore) Pending() []HostKey {
	id, err := s.projectID()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	keys, err := s.st.ListHostKeys(ctx, id)
	if err != nil {
		return nil
	}
	out := make([]HostKey, 0, len(keys))
	for _, key := range keys {
		if key.Status == store.HostKeyApproved {
			continue
		}
		out = append(out, HostKey{
			Host:        key.Host,
			Fingerprint: key.Fingerprint,
			PublicKey:   key.PublicKey,
			Status:      key.Status,
			FirstSeen:   key.FirstSeen,
		})
	}
	return out
}

// Approve trusts a pending host key of this project.
func (s *HostKeyStore) Approve(host, fingerprint string) error {
	id, err := s.projectID()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err = s.st.ApproveHostKey(ctx, id, host, fingerprint)
	switch {
	case errors.Is(err, store.ErrNoPendingHostKey):
		return fmt.Errorf("%w for %s", ErrNoPendingKey, host)
	case errors.Is(err, store.ErrHostKeyFingerprintMismatch):
		return fmt.Errorf("%w for %s", ErrFingerprintMismatch, host)
	case err != nil:
		return err
	}
	return nil
}

// Reject removes a pending host key of this project.
func (s *HostKeyStore) Reject(host string) error {
	id, err := s.projectID()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err = s.st.RejectHostKey(ctx, id, host)
	if errors.Is(err, store.ErrNoPendingHostKey) {
		return fmt.Errorf("%w for %s", ErrNoPendingKey, host)
	}
	return err
}

// stripPort removes a trailing :port from an SSH callback host, which may
// arrive either with or without one depending on the dial form.
func stripPort(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

// EncodeKey is used by the bridge to pass public keys as JSON strings.
func EncodeKey(key ssh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(key.Marshal())
}
