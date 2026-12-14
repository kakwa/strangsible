// Package vault provides the client strangsible needs for Vault (or OpenBao):
// an AppRole login and the KV v2 secrets engine, used to read the values of
// vault-type secrets. It wraps the OpenBao API client, which speaks the same
// wire protocol as Vault.
package vault

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/openbao/openbao/api/v2"

	"github.com/kakwa/strangsible/config"
)

// ErrNotFound reports that no KV secret exists at the requested path.
var ErrNotFound = errors.New("vault secret not found")

// Client talks to one Vault server (optionally one namespace) with an
// AppRole login and caches the resulting client token until shortly
// before its lease expires.
type Client struct {
	kv        string
	authMount string
	roleID    string
	secretID  string
	http      *api.Client

	mu         sync.Mutex
	token      string
	tokenUntil time.Time
}

// New builds a client from the resolved vault block of server.yml. The role
// and secret IDs are read from their files when configured, and the CA
// certificate, when given, pins the TLS roots.
func New(v cfg.VaultConfig) (*Client, error) {
	roleID, err := credential(v.RoleID, v.RoleIDFile, "role_id")
	if err != nil {
		return nil, err
	}
	secretID, err := credential(v.SecretID, v.SecretIDFile, "secret_id")
	if err != nil {
		return nil, err
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if v.CACertFile != "" {
		//nolint:gosec // G304: path is an operator-specified configuration file
		pem, err := os.ReadFile(v.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read Vault CA certificate %q: %w", v.CACertFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("vault CA certificate %q contains no PEM certificates", v.CACertFile)
		}
		tlsConfig.RootCAs = pool
	}

	ac, err := api.NewClient(&api.Config{
		Address:            strings.TrimRight(v.Addr, "/"),
		HttpClient:         &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}},
		Timeout:            15 * time.Second,
		DisableEnvironment: true,
	})
	if err != nil {
		return nil, fmt.Errorf("build vault client: %w", err)
	}
	if v.Namespace != "" {
		ac.SetNamespace(v.Namespace)
	}

	return &Client{
		kv:        v.KV,
		authMount: v.AuthMount,
		roleID:    roleID,
		secretID:  secretID,
		http:      ac,
	}, nil
}

// ReadKV reads the latest version of the KV v2 secret at path, relative to
// the configured KV mount, and returns its string data. It returns
// ErrNotFound when no secret exists at the path.
func (c *Client) ReadKV(ctx context.Context, path string) (map[string]string, error) {
	if err := c.ensureToken(ctx); err != nil {
		return nil, err
	}
	secret, err := c.http.Logical().ReadWithContext(ctx, c.kvPath(path))
	if err != nil {
		return nil, fmt.Errorf("read vault secret %q: %w", path, err)
	}
	if secret == nil || secret.Data == nil {
		return nil, ErrNotFound
	}
	// A KV v2 read nests the secret data under the "data" key, alongside
	// the version metadata.
	nested, ok := secret.Data["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("read vault secret %q: unexpected response shape", path)
	}
	data := make(map[string]string, len(nested))
	for key, value := range nested {
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("read vault secret %q: key %q is not a string", path, key)
		}
		data[key] = s
	}
	return data, nil
}

// approleLogin is an api.AuthMethod for the AppRole auth backend. The
// OpenBao API client does not ship an AppRole helper, so the login request
// is built here.
type approleLogin struct {
	mount    string
	roleID   string
	secretID string
}

func (a approleLogin) Login(ctx context.Context, client *api.Client) (*api.Secret, error) {
	return client.Logical().WriteWithContext(ctx,
		"auth/"+url.PathEscape(a.mount)+"/login",
		map[string]any{
			"role_id":   a.roleID,
			"secret_id": a.secretID,
		})
}

// ensureToken refreshes the cached client token through an AppRole login
// when it is missing or expires within the next minute.
func (c *Client) ensureToken(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Add(10*time.Second).Before(c.tokenUntil) {
		return nil
	}
	secret, err := c.http.Auth().Login(ctx, approleLogin{
		mount:    c.authMount,
		roleID:   c.roleID,
		secretID: c.secretID,
	})
	if err != nil {
		return fmt.Errorf("vault AppRole login: %w", err)
	}
	if secret.Auth == nil || secret.Auth.ClientToken == "" {
		return errors.New("vault AppRole login returned no client token")
	}
	lease := time.Duration(secret.Auth.LeaseDuration) * time.Second
	// A lease shorter than a minute is too short to use safely: the next
	// request will log in again.
	c.token = secret.Auth.ClientToken
	c.tokenUntil = time.Now().Add(max(lease-time.Minute, 0))
	return nil
}

// kvPath builds the API path of a KV v2 secret: the KV mount, the "data"
// element and the escaped path segments.
func (c *Client) kvPath(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return c.kv + "/data/" + strings.Join(segments, "/")
}

// credential resolves an AppRole credential from a file when a path is
// given, otherwise from the inline value.
func credential(inline, path, label string) (string, error) {
	if path != "" {
		//nolint:gosec // G304: path is an operator-specified configuration file
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read Vault AppRole %s file %q: %w", label, path, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	if inline == "" {
		return "", fmt.Errorf("vault AppRole %s is empty", label)
	}
	return inline, nil
}
