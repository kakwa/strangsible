package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kakwa/strangsible/auth"
	"gorm.io/gorm"
)

// UserRecord is the users table: one row per local UI account. Users are
// global to the server; their roles are stored with the account itself.
type UserRecord struct {
	ID    uint64 `gorm:"primaryKey"`
	Name  string `gorm:"size:255;uniqueIndex"`
	Hash  string `gorm:"size:512"` // argon2id PHC string
	Roles string `gorm:"size:512"` // comma-separated role names
}

// TableName pins the table name; gorm's default for UserRecord would be
// user_records.
func (UserRecord) TableName() string { return "users" }

// splitRoles parses the comma-separated roles column.
func splitRoles(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// joinRoles renders role names for the comma-separated roles column.
func joinRoles(roles []string) string {
	return strings.Join(roles, ",")
}

// validateRoles rejects unknown role names before they reach the table.
func validateRoles(roles []string) error {
	for _, r := range roles {
		if _, err := auth.ParseRole(r); err != nil {
			return err
		}
	}
	return nil
}

// UserStore implements auth.UserStore on the users table.
type UserStore struct {
	db *gorm.DB
}

// Users returns the auth.UserStore backed by this database.
func (d *DB) Users() *UserStore {
	return &UserStore{db: d.gdb}
}

func (u *UserStore) CreateUser(ctx context.Context, name, passwordHash string, roles ...string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("db: user name is empty")
	}
	if err := validateRoles(roles); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	if err := u.db.WithContext(ctx).Create(&UserRecord{Name: name, Hash: passwordHash, Roles: joinRoles(roles)}).Error; err != nil {
		// The postgres driver translates unique-constraint violations
		// (SQLSTATE 23505) into gorm.ErrDuplicatedKey.
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return fmt.Errorf("db: user %q already exists", name)
		}
		return err
	}
	return nil
}

func (u *UserStore) GetUser(ctx context.Context, name string) (*auth.User, error) {
	var rec UserRecord
	if err := u.db.WithContext(ctx).Where("name = ?", name).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, auth.ErrNotFound
		}
		return nil, err
	}
	return &auth.User{Name: rec.Name, Roles: splitRoles(rec.Roles), Hash: rec.Hash}, nil
}

func (u *UserStore) ListUsers(ctx context.Context) ([]*auth.User, error) {
	var recs []UserRecord
	if err := u.db.WithContext(ctx).Order("name").Find(&recs).Error; err != nil {
		return nil, err
	}
	out := make([]*auth.User, 0, len(recs))
	for _, r := range recs {
		out = append(out, &auth.User{Name: r.Name, Roles: splitRoles(r.Roles), Hash: r.Hash})
	}
	return out, nil
}

func (u *UserStore) CountUsers(ctx context.Context) (int, error) {
	var n int64
	if err := u.db.WithContext(ctx).Model(&UserRecord{}).Count(&n).Error; err != nil {
		return 0, err
	}
	return int(n), nil
}

func (u *UserStore) UpdateUser(ctx context.Context, name, passwordHash string, roles []string) error {
	if roles != nil {
		if err := validateRoles(roles); err != nil {
			return fmt.Errorf("db: %w", err)
		}
	}
	var rec UserRecord
	if err := u.db.WithContext(ctx).Where("name = ?", name).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return auth.ErrNotFound
		}
		return err
	}
	updates := map[string]any{}
	if passwordHash != "" {
		updates["hash"] = passwordHash
	}
	if roles != nil {
		updates["roles"] = joinRoles(roles)
	}
	if len(updates) == 0 {
		return nil // the user exists; nothing to change
	}
	return u.db.WithContext(ctx).Model(&UserRecord{}).Where("name = ?", name).Updates(updates).Error
}

func (u *UserStore) RemoveUser(ctx context.Context, name string) error {
	res := u.db.WithContext(ctx).Where("name = ?", name).Delete(&UserRecord{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return auth.ErrNotFound
	}
	return nil
}

func (u *UserStore) Close() error { return nil }
