// Command stackload prepares the database of the docker-compose test stack:
// it creates the schema, loads the test dataset (the projects and internal
// secrets of tests/project.yml) and loads the shared Ed25519 SSH key of
// docker-compose/ssh/ into every project. It goes through the real store
// APIs (the same ones the server uses at startup), so the generated rows are
// exactly what the server, API and UI read. Secrets and SSH keys are stored
// encrypted with the encryption.key from the server configuration file, the
// same way the server writes them.
//
// It works for both SQLite and PostgreSQL: a bare file path (or a sqlite://,
// sqlite3:// or file: URI) opens SQLite, a postgres:// or postgresql:// URI
// opens PostgreSQL. The steps are idempotent, so re-running them after a
// server restart is safe.
//
// Commands:
//
//	init     open the database and create the schema (store.Open migrates)
//	dataset  sync the projects from tests/project.yml and load the internal
//	         secrets the playbooks declare
//	keys     load the Ed25519 private key from docker-compose/ssh/ into every
//	         project, under the name "deploy"
//	all      everything above, in order (the default)
//
// Examples (from the repository root, against the compose stack's
// PostgreSQL by default):
//
//	go run ./tests/stackload                              # everything: init + dataset + keys
//	go run ./tests/stackload -dsn tests/strangsible-test.db # against a SQLite file instead
//	go run ./tests/stackload keys                        # just the key, into the default database
//
// The dataset step resolves the same configuration files the server reads,
// so load it with the config the server is running (the defaults here match
// the dedicated test configuration in tests/). Load the dataset after the
// projects exist in the config: the server replaces the projects table from
// project.yml at every startup and would delete rows the tool synced for
// projects the config no longer lists.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/cipher"
)

type options struct {
	Command string
	DSN     string
	Server  string
	Project string
	KeyFile string
	KeyName string
	Reset   bool
}

// secretSpec is one internal secret the test dataset loads.
type secretSpec struct {
	Name  string
	Value string
}

// secretsFor lists the internal secrets the test dataset loads per project.
// stack-multi's playbook declares marker_secret in .strangsible.yml and fails
// the run before any task starts if it is missing.
var secretsFor = map[string][]secretSpec{
	"stack-multi": {{Name: "marker_secret", Value: "demo-secret-value"}},
}

func main() {
	o, err := parseArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	if err := run(o); err != nil {
		log.Fatal(err)
	}
}

func parseArgs(args []string) (options, error) {
	var o options
	o.Command = "all"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		o.Command = args[0]
		args = args[1:]
	}
	switch o.Command {
	case "init", "dataset", "keys", "all":
	default:
		return o, fmt.Errorf("unknown command %q (want init, dataset, keys or all)", o.Command)
	}
	fs := flag.NewFlagSet("stackload", flag.ExitOnError)
	fs.StringVar(&o.DSN, "dsn", "postgres://postgres@127.0.0.1:5432/strangsible",
		"Postgres DSN or SQLite file path (relative paths resolve against the current directory)")
	fs.StringVar(&o.Server, "server", "tests/server.yml",
		"path to the server configuration file")
	fs.StringVar(&o.Project, "project", "tests/project.yml",
		"path to the project configuration file")
	fs.StringVar(&o.KeyFile, "key-file", "docker-compose/ssh/id_ed25519",
		"path to the Ed25519 private key to load")
	fs.StringVar(&o.KeyName, "key-name", "deploy",
		"name of the SSH key row stored per project")
	fs.BoolVar(&o.Reset, "reset", false,
		"delete an existing SQLite database file before init")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if strings.TrimSpace(o.DSN) == "" {
		return o, errors.New("dsn is required")
	}
	return o, nil
}

func run(o options) error {
	switch o.Command {
	case "init":
		return runInit(o)
	case "dataset":
		return runDataset(o)
	case "keys":
		return runKeys(o)
	default:
		if err := runInit(o); err != nil {
			return err
		}
		if err := runDataset(o); err != nil {
			return err
		}
		return runKeys(o)
	}
}

// runInit opens the store, which creates the schema (store.Open runs the
// migrations for every model). It also applies -reset for SQLite.
func runInit(o options) error {
	ctx := context.Background()
	if o.Reset {
		path, ok := sqlitePath(o.DSN)
		if !ok {
			return errors.New("-reset only supports SQLite files; create an empty PostgreSQL database instead")
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %q: %w", path, err)
		}
		log.Printf("removed %s", path)
	}
	if path, ok := sqlitePath(o.DSN); ok {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
	}
	d, err := store.Open(ctx, o.DSN)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			log.Printf("close store: %v", err)
		}
	}()
	log.Printf("schema initialized (dsn=%s)", o.DSN)
	return nil
}

// runDataset resolves the project config exactly as the server does and
// syncs it into the store, then loads the internal secrets the test
// playbooks declare.
func runDataset(o options) error {
	ctx := context.Background()
	conf, err := cfg.Load(o.Server, o.Project)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	// The server opens the store with the cipher from server.yml, so the
	// seeded rows must be written encrypted the same way.
	c, err := cipher.NewFromBase64(conf.Server.Encryption.Key)
	if err != nil {
		return fmt.Errorf("parse encryption key: %w", err)
	}
	d, err := store.Open(ctx, o.DSN, store.WithCipher(c))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			log.Printf("close store: %v", err)
		}
	}()

	names := make([]string, 0, len(conf.Projects))
	for _, p := range conf.Projects {
		names = append(names, p.Name)
	}
	if err := d.SyncProjects(ctx, conf.Projects); err != nil {
		return fmt.Errorf("sync projects: %w", err)
	}
	log.Printf("synced %d projects: %s", len(names), strings.Join(names, ", "))

	for _, p := range conf.Projects {
		specs := secretsFor[p.Name]
		if len(specs) == 0 {
			continue
		}
		projectID, err := d.ProjectID(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("resolve project %q: %w", p.Name, err)
		}
		existing, err := d.ListSecrets(ctx, projectID)
		if err != nil {
			return fmt.Errorf("list secrets of %q: %w", p.Name, err)
		}
		for _, s := range specs {
			if have := findSecret(existing, s.Name); have != nil {
				if len(have.Values) > 0 && have.Values[len(have.Values)-1] == s.Value {
					log.Printf("secret %q of %q: unchanged", s.Name, p.Name)
					continue
				}
				if _, err := d.UpdateSecret(ctx, projectID, s.Name, nil, []string{s.Value}); err != nil {
					return fmt.Errorf("update secret %q of %q: %w", s.Name, p.Name, err)
				}
				log.Printf("secret %q of %q: rotated", s.Name, p.Name)
				continue
			}
			if err := d.AddSecret(ctx, store.SecretRecord{
				ProjectID: projectID,
				Name:      s.Name,
				Values:    []string{s.Value},
			}); err != nil {
				return fmt.Errorf("add secret %q of %q: %w", s.Name, p.Name, err)
			}
			log.Printf("secret %q of %q: created", s.Name, p.Name)
		}
	}
	return nil
}

// runKeys reads the shared Ed25519 private key and stores it under the
// given name for every project in the project config. An existing key of the
// same name is replaced when its material differs (a rotation) and left
// alone when it matches.
func runKeys(o options) error {
	ctx := context.Background()
	keyPEM, err := os.ReadFile(o.KeyFile)
	if err != nil {
		return fmt.Errorf("read key file: %w", err)
	}
	if _, err := ssh.ParsePrivateKey(keyPEM); err != nil {
		return fmt.Errorf("parse private key %s: %w", o.KeyFile, err)
	}
	conf, err := cfg.Load(o.Server, o.Project)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	c, err := cipher.NewFromBase64(conf.Server.Encryption.Key)
	if err != nil {
		return fmt.Errorf("parse encryption key: %w", err)
	}
	d, err := store.Open(ctx, o.DSN, store.WithCipher(c))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			log.Printf("close store: %v", err)
		}
	}()

	for _, p := range conf.Projects {
		projectID, err := d.ProjectID(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("resolve project %q: %w", p.Name, err)
		}
		keys, err := d.ListSSHKeys(ctx, projectID)
		if err != nil {
			return fmt.Errorf("list keys of %q: %w", p.Name, err)
		}
		found := false
		for _, k := range keys {
			if k.Name != o.KeyName {
				continue
			}
			found = true
			if k.PrivateKey == string(keyPEM) {
				log.Printf("key %q of %q: unchanged", o.KeyName, p.Name)
			} else {
				if err := d.DeleteSSHKey(ctx, projectID, o.KeyName); err != nil {
					return fmt.Errorf("replace key %q of %q: %w", o.KeyName, p.Name, err)
				}
				if err := d.AddSSHKey(ctx, store.SSHKeyRecord{
					ProjectID:  projectID,
					Name:       o.KeyName,
					PrivateKey: string(keyPEM),
				}); err != nil {
					return fmt.Errorf("replace key %q of %q: %w", o.KeyName, p.Name, err)
				}
				log.Printf("key %q of %q: replaced", o.KeyName, p.Name)
			}
			break
		}
		if found {
			continue
		}
		if err := d.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  projectID,
			Name:       o.KeyName,
			PrivateKey: string(keyPEM),
		}); err != nil {
			return fmt.Errorf("add key %q of %q: %w", o.KeyName, p.Name, err)
		}
		log.Printf("key %q of %q: created", o.KeyName, p.Name)
	}
	return nil
}

func findSecret(secrets []store.SecretRecord, name string) *store.SecretRecord {
	for i := range secrets {
		if secrets[i].Name == name {
			return &secrets[i]
		}
	}
	return nil
}

// isPostgres reports whether the DSN opens a PostgreSQL database.
func isPostgres(dsn string) bool {
	s := strings.ToLower(strings.TrimSpace(dsn))
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// sqlitePath resolves a SQLite DSN to its file path, mirroring the store's
// dialect selection. The second return value is false for Postgres DSNs.
func sqlitePath(dsn string) (string, bool) {
	s := strings.TrimSpace(dsn)
	if isPostgres(s) {
		return "", false
	}
	for _, prefix := range []string{"sqlite3://", "sqlite://", "file:"} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			s = s[len(prefix):]
			break
		}
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[:i] // drop SQLite URI parameters (e.g. ?mode=rwc)
	}
	if s == "" {
		return "", false
	}
	return s, true
}
