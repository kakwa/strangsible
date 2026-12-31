// Package store implements the Store interface on PostgreSQL or SQLite via
// gorm; the flavor comes from the DSN at Open time, so one build serves either.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/utils/cipher"
	"github.com/kakwa/strangsible/utils/logging"
	"github.com/kakwa/strangsible/utils/sqlitedsn"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// DB is a Store backed by PostgreSQL or SQLite.
type DB struct {
	gdb       *gorm.DB
	logger    *zap.SugaredLogger
	cipher    *cipher.Cipher
	runSubsMu sync.Mutex
	runSubs   map[uuid.UUID]map[chan struct{}]struct{}
}

// SubscribeRun registers an in-process wakeup channel for updates to runID
// (run state changes and newly recorded tasks on this node). Multi-node
// readers combine this with a periodic DB poll so updates from other nodes are
// picked up too. Call the returned unsubscribe function when done.
func (d *DB) SubscribeRun(runID uuid.UUID) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	d.runSubsMu.Lock()
	if d.runSubs == nil {
		d.runSubs = make(map[uuid.UUID]map[chan struct{}]struct{})
	}
	subs := d.runSubs[runID]
	if subs == nil {
		subs = make(map[chan struct{}]struct{})
		d.runSubs[runID] = subs
	}
	subs[ch] = struct{}{}
	d.runSubsMu.Unlock()

	unsub := func() {
		d.runSubsMu.Lock()
		if subs := d.runSubs[runID]; subs != nil {
			delete(subs, ch)
			if len(subs) == 0 {
				delete(d.runSubs, runID)
			}
		}
		d.runSubsMu.Unlock()
	}
	return ch, unsub
}

// notifyRun signals any local subscribers waiting on updates for runID.
func (d *DB) notifyRun(runID uuid.UUID) {
	if runID == uuid.Nil {
		return
	}
	d.runSubsMu.Lock()
	subs := d.runSubs[runID]
	for ch := range subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	d.runSubsMu.Unlock()
}

// OpenOption customizes the database handle.
type OpenOption func(*openConfig)

type openConfig struct {
	logger      *zap.Logger
	queryLogger *zap.Logger
	cipher      *cipher.Cipher
}

// WithLogger makes the store emit component-tagged structured logs through the
// given logger. The default is a no-op logger.
func WithLogger(logger *zap.Logger) OpenOption {
	return func(c *openConfig) { c.logger = logger }
}

// WithQueryLogger routes gorm's SQL statements and errors through the given
// logger, independent of the store's own logs; default is gorm's silent logger.
func WithQueryLogger(logger *zap.Logger) OpenOption {
	return func(c *openConfig) { c.queryLogger = logger }
}

// WithCipher enables symmetric at-rest encryption of secret values and SSH
// keys: writes encrypt, reads decrypt; values written before it stay readable.
func WithCipher(c *cipher.Cipher) OpenOption {
	return func(cfg *openConfig) { cfg.cipher = c }
}

// queryLoggerFor returns the configured zap-backed gorm logger, or gorm's
// silent default so stores opened without one (tests, the CLI) log nothing.
func queryLoggerFor(conf openConfig) gormlogger.Interface {
	if conf.queryLogger == nil {
		return gormlogger.Default.LogMode(gormlogger.Silent)
	}
	return newGormLogger(conf.queryLogger)
}

// Connection retry tuning for Open: a transient outage is retried with a
// growing pause instead of failing immediately; the context bounds retries.
const (
	connectTimeout     = 5 * time.Second
	connectBackoff     = 100 * time.Millisecond
	connectBackoffMax  = 30 * time.Second
	connectMaxAttempts = 10
)

// Open connects to the database described by dsn and migrates the schema; the
// backend comes from the DSN: postgres:// means PostgreSQL, else SQLite.
func Open(ctx context.Context, dsn string, opts ...OpenOption) (*DB, error) {
	conf := openConfig{}
	for _, opt := range opts {
		opt(&conf)
	}
	lg := logging.WithComponent(conf.logger, logging.ComponentDB)

	d, err := dialectorFor(dsn)
	if err != nil {
		return nil, fmt.Errorf("resolve database dialect: %w", err)
	}
	// The gorm SQL logger is fixed for the handle's lifetime: it reflects the
	// configured database_logs level, or stays silent without a query logger.
	gl := queryLoggerFor(conf)

	// Open with backoff: a transient outage must not fail startup, so each attempt
	// opens and pings a fresh pool, closing it on failure; the context bounds retries.
	var gdb *gorm.DB
	var lastErr error
	backoff := connectBackoff
	for attempt := 1; attempt <= connectMaxAttempts; attempt++ {
		if attempt > 1 {
			lg.Warnw("database connection failed, retrying",
				"attempt", attempt-1, "error", lastErr, "backoff", backoff)
			if !sleepFor(ctx, backoff) {
				return nil, fmt.Errorf("connect database: %w", lastErr)
			}
			backoff *= 2
			if backoff > connectBackoffMax {
				backoff = connectBackoffMax
			}
		}
		gdb, err = openOnce(ctx, d, gl)
		if err == nil {
			break
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}

	// Runs, recaps, task history, secrets and SSH tables carry foreign keys to
	// projects, hosts or runs, so deleting a project removes all of its data.
	if err := gdb.WithContext(ctx).AutoMigrate(
		&UserRecord{}, &Project{}, &Playbook{}, &Host{},
		&RunRecord{}, &HostRun{}, &TaskRun{}, &TokenRecord{}, &SessionRecord{},
		&OAuthStateRecord{}, &SSHBackoffRecord{},
		&SSHKeyRecord{}, &HostKeyRecord{}, &SecretRecord{}, &WebhookEventRecord{}, &WebhookKeyRecord{}, &VersionRecord{},
	); err != nil {
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	// Record the schema version this build applied, so the database keeps an
	// audit trail of which releases migrated it (see VersionRecord).
	if err := recordSchemaVersion(gdb.WithContext(ctx), lg); err != nil {
		return nil, fmt.Errorf("record schema version: %w", err)
	}
	lg.Infow("database opened", "backend", d.name, "encrypted", conf.cipher != nil)
	return &DB{gdb: gdb, logger: lg, cipher: conf.cipher}, nil
}

// openOnce makes one attempt to open the database and ping it, releasing any
// acquired resources on failure. gl is the gorm SQL logger for the handle.
func openOnce(ctx context.Context, d dialect, gl gormlogger.Interface) (*gorm.DB, error) {
	gdb, err := gorm.Open(d.open, &gorm.Config{
		Logger:         gl,
		TranslateError: true,
	})
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("acquire sql.DB: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return gdb, nil
}

// sleepFor pauses for d, returning false if ctx is done first.
func sleepFor(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (d *DB) Close() error {
	sqlDB, err := d.gdb.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// dialect is the resolved SQL flavor for one configured DSN.
type dialect struct {
	// name is "postgres" or "sqlite"; it identifies the flavor so callers can
	// apply flavor-specific migration steps.
	name string
	// open is the gorm dialector for the resolved flavor.
	open gorm.Dialector
}

// dialectorFor returns the gorm dialector matching dsn, so one binary serves
// either backend: a postgres:// URI selects PostgreSQL, anything else SQLite.
func dialectorFor(dsn string) (dialect, error) {
	s := strings.TrimSpace(dsn)
	if s == "" {
		return dialect{}, fmt.Errorf("empty database DSN")
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		// pgx needs the scheme, so pass the DSN through unchanged.
		return dialect{name: "postgres", open: postgres.Open(s)}, nil
	}
	// sqlitedsn.DSN strips any sqlite:// scheme and appends the shared pragmas.
	return dialect{name: "sqlite", open: sqlite.Open(sqlitedsn.DSN(s))}, nil
}

// encValue encrypts v for at-rest storage, or returns it unchanged when
// encryption is not enabled or the value is empty.
func (d *DB) encValue(v string) (string, error) {
	if d.cipher == nil || v == "" {
		return v, nil
	}
	return d.cipher.Encrypt(v)
}

// decValue decrypts v read from storage, or returns it unchanged when the
// store has no cipher; a non-empty value lacking the prefix is an error.
func (d *DB) decValue(v string) (string, error) {
	if d.cipher == nil || v == "" {
		return v, nil
	}
	return d.cipher.Decrypt(v)
}

// firstWhere fetches one row matching query, mapping gorm.ErrRecordNotFound to notFound.
func firstWhere[T any](db *gorm.DB, notFound error, query any, args ...any) (T, error) {
	var rec T
	if err := db.Where(query, args...).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return rec, notFound
		}
		return rec, err
	}
	return rec, nil
}

// deleteWhere deletes rows matching query, returning notFound when nothing was removed.
func deleteWhere[T any](db *gorm.DB, notFound error, query any, args ...any) error {
	res := db.Where(query, args...).Delete(new(T))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return notFound
	}
	return nil
}

// listByProject returns every row of T belonging to projectID, ordered by order.
func listByProject[T any](db *gorm.DB, projectID uint64, order string) ([]T, error) {
	var out []T
	err := db.Where("project_id = ?", projectID).Order(order).Find(&out).Error
	return out, err
}
