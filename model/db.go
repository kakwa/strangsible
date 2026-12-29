// Package store implements the Store interface on PostgreSQL or SQLite via
// gorm; the flavor comes from the DSN at Open time, so one build serves either.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/utils/cipher"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// DB is a Store backed by PostgreSQL or SQLite.
type DB struct {
	gdb    *gorm.DB
	logger *zap.SugaredLogger
	cipher *cipher.Cipher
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
	return logging.NewGormLogger(conf.queryLogger)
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
		&UserRecord{}, &Project{}, &Host{},
		&RunRecord{}, &HostRun{}, &TaskState{}, &TaskRunResult{}, &TokenRecord{}, &SessionRecord{},
		&SSHKeyRecord{}, &HostKeyRecord{}, &SecretRecord{}, &VersionRecord{},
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
