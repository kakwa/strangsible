package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// ldapDialTimeout bounds the TCP/TLS dial to the directory.
const ldapDialTimeout = 10 * time.Second

// Identity is an authenticated external identity: a username and the groups
// it belongs to. Groups feed role resolution.
type Identity struct {
	Name   string
	Groups []string
}

// LDAPConfig configures LDAP-backed login.
type LDAPConfig struct {
	// URL of the LDAP server, e.g. ldap://127.0.0.1:389 or
	// ldaps://127.0.0.1:636.
	URL string
	// BaseDN is the search base for user lookups.
	BaseDN string
	// UserFilter is the search filter for the user entry; %s is replaced
	// with the escaped username. Defaults to "(uid=%s)".
	UserFilter string
	// BindDN and BindPassword are an optional service account used for the
	// search; leave empty for an anonymous search.
	BindDN       string
	BindPassword string
	// GroupBaseDN is the search base for group entries. Empty disables
	// group (and therefore group-based role) resolution.
	GroupBaseDN string
	// GroupUserAttr is the group attribute that holds member DNs.
	// Defaults to "member".
	GroupUserAttr string
	// SkipTLSVerify disables TLS certificate verification.
	SkipTLSVerify bool
	// CAFile is the path to a PEM file with CA certificate(s) to trust for
	// ldaps:// connections; empty uses the system root CAs. It is loaded at
	// construction, not per dial.
	CAFile string
}

// LDAPClient authenticates users against an LDAP directory and resolves their
// group memberships. It is safe for concurrent use.
type LDAPClient struct {
	cfg LDAPConfig
	// rootCAs is the trust pool built from cfg.CAFile, or nil to use the
	// system root CAs.
	rootCAs *x509.CertPool
}

// NewLDAPClient returns a validated LDAPClient from cfg.
func NewLDAPClient(cfg LDAPConfig) (*LDAPClient, error) {
	if cfg.URL == "" {
		return nil, errors.New("auth: ldap url is required")
	}
	if cfg.BaseDN == "" {
		return nil, errors.New("auth: ldap base_dn is required")
	}
	if cfg.UserFilter == "" {
		cfg.UserFilter = "(uid=%s)"
	}
	if cfg.GroupUserAttr == "" {
		cfg.GroupUserAttr = "member"
	}
	c := &LDAPClient{cfg: cfg}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile) //nolint:gosec // path comes from the operator's ca_file configuration
		if err != nil {
			return nil, fmt.Errorf("auth: read ldap ca_file %q: %w", cfg.CAFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("auth: ldap ca_file %q contains no valid certificates", cfg.CAFile)
		}
		c.rootCAs = pool
	}
	return c, nil
}

// ErrLDAPAuth is returned when the LDAP server rejects the credentials.
var ErrLDAPAuth = errors.New("auth: invalid LDAP credentials")

// Authenticate verifies username/password against the directory and returns
// the identity with its group memberships.
func (c *LDAPClient) Authenticate(ctx context.Context, username, password string) (*Identity, error) {
	if username == "" || password == "" {
		return nil, ErrLDAPAuth
	}
	// Bound the whole authentication so a wedged directory cannot hold a
	// login request indefinitely.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: ldap dial: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if err := c.bindService(conn); err != nil {
		return nil, err
	}

	dn, err := c.findUser(ctx, conn, username)
	if err != nil {
		return nil, err
	}

	// Resolve group membership with the service account before the user
	// bind: the user's own ACLs may not reach the group subtree, and group
	// membership is not a secret. The user bind then verifies the password.
	groups, err := c.groupsFor(ctx, conn, dn)
	if err != nil {
		return nil, err
	}

	if err := conn.Bind(dn, password); err != nil {
		return nil, ErrLDAPAuth
	}
	return &Identity{Name: username, Groups: groups}, nil
}

func (c *LDAPClient) dial(ctx context.Context) (*ldap.Conn, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	opts := []ldap.DialOpt{
		ldap.DialWithDialer(&net.Dialer{Timeout: ldapDialTimeout}),
	}
	// Only a TLS (ldaps://) dial consumes the TLS config; go-ldap ignores
	// it for the plain ldap scheme.
	if c.rootCAs != nil || c.cfg.SkipTLSVerify {
		tc := &tls.Config{RootCAs: c.rootCAs}
		if c.cfg.SkipTLSVerify {
			tc.InsecureSkipVerify = true //nolint:gosec // explicit opt-in in config
		}
		opts = append(opts, ldap.DialWithTLSConfig(tc))
	}
	return ldap.DialURL(c.cfg.URL, opts...)
}

// search runs one LDAP search to completion, reporting cancellation of ctx as
// an error and asking the directory to stop the search.
func (c *LDAPClient) search(ctx context.Context, conn *ldap.Conn, req *ldap.SearchRequest) (*ldap.SearchResult, error) {
	res := &ldap.SearchResult{}
	r := conn.SearchAsync(ctx, req, 10)
	for r.Next() {
		if e := r.Entry(); e != nil {
			res.Entries = append(res.Entries, e)
		}
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	res.Controls = r.Controls()
	return res, nil
}

func (c *LDAPClient) bindService(conn *ldap.Conn) error {
	if c.cfg.BindDN == "" {
		return nil
	}
	if err := conn.Bind(c.cfg.BindDN, c.cfg.BindPassword); err != nil {
		return fmt.Errorf("auth: ldap service bind: %w", err)
	}
	return nil
}

func (c *LDAPClient) findUser(ctx context.Context, conn *ldap.Conn, username string) (string, error) {
	filter := strings.ReplaceAll(c.cfg.UserFilter, "%s", ldap.EscapeFilter(username))
	req := &ldap.SearchRequest{
		BaseDN:     c.cfg.BaseDN,
		Scope:      ldap.ScopeWholeSubtree,
		Filter:     filter,
		Attributes: []string{"dn"},
		SizeLimit:  1,
	}
	res, err := c.search(ctx, conn, req)
	if err != nil {
		return "", fmt.Errorf("auth: ldap user search: %w", err)
	}
	if len(res.Entries) != 1 {
		return "", ErrLDAPAuth
	}
	return res.Entries[0].DN, nil
}

func (c *LDAPClient) groupsFor(ctx context.Context, conn *ldap.Conn, userDN string) ([]string, error) {
	if c.cfg.GroupBaseDN == "" {
		return nil, nil
	}
	filter := fmt.Sprintf("(%s=%s)", c.cfg.GroupUserAttr, ldap.EscapeFilter(userDN))
	req := &ldap.SearchRequest{
		BaseDN:     c.cfg.GroupBaseDN,
		Scope:      ldap.ScopeWholeSubtree,
		Filter:     filter,
		Attributes: []string{"cn"},
	}
	res, err := c.search(ctx, conn, req)
	if err != nil {
		return nil, fmt.Errorf("auth: ldap group search: %w", err)
	}
	var groups []string
	for _, entry := range res.Entries {
		if v := entry.GetAttributeValue("cn"); v != "" {
			groups = append(groups, v)
		}
	}
	return groups, nil
}
