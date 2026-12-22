package ssh

import (
	"bytes"
	"context"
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

// HostKeyDB is the narrow store view HostKeyStore needs; *store.DB implements
// it, keeping the SSH package independent of unrelated store methods.
type HostKeyDB interface {
	ProjectID(ctx context.Context, name string) (uint64, error)
	ListHostKeys(ctx context.Context, projectID uint64) ([]store.HostKeyRecord, error)
	SaveHostKey(ctx context.Context, key store.HostKeyRecord) error
}

// HostKey describes a key seen for a host. Keys are stored per project: every
// playbook of the project shares the same trust decisions.
type HostKey struct {
	Host        string    `json:"host"`
	Fingerprint string    `json:"fingerprint"`
	PublicKey   string    `json:"public_key"`
	Status      string    `json:"status"`
	FirstSeen   time.Time `json:"first_seen"`
}

// HostKeyStore persists host key trust decisions in the database and builds
// SSH callbacks; keys are scoped to one project shared by all its playbooks.
type HostKeyStore struct {
	policy   cfg.HostKeyPolicy
	conf     cfg.SSHConfig
	st       HostKeyDB
	project  string
	caKeys   []ssh.PublicKey
	callback ssh.HostKeyCallback
}

// NewHostKeyStore creates a store from configuration. st and project are
// required for the api and auto policies; file-based policies ignore them.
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

// projectID resolves the project row lazily: workers can start before the
// master's startup sync has inserted it, so it cannot be cached.
func (s *HostKeyStore) projectID(ctx context.Context) (uint64, error) {
	if s.st == nil {
		return 0, errors.New("host key store has no database")
	}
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

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	id, err := s.projectID(ctx)
	if err != nil {
		return err
	}
	record.ProjectID = id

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

// stripPort removes a trailing :port from an SSH callback host, which may
// arrive either with or without one depending on the dial form.
func stripPort(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}
