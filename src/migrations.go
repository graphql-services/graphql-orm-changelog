package src

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/graphql-services/graphql-orm-changelog/gen"
	"github.com/jinzhu/gorm"
	"gopkg.in/gormigrate.v1"
)

const changesColumnNewValueIndex = "idx_column_newvalue_logid"

// GetMigrations ...
func GetMigrations(db *gen.DB) []*gormigrate.Migration {
	return []*gormigrate.Migration{
		&gormigrate.Migration{
			ID: "0000_INIT",
			Migrate: func(tx *gorm.DB) error {
				return db.AutoMigrate()
			},
			Rollback: func(tx *gorm.DB) error {
				// there's not much we can do if initialization/automigration fails
				return nil
			},
		},
		&gormigrate.Migration{
			ID: "0001_CHANGES_COLUMN_NEWVALUE_INDEX",
			Migrate: func(tx *gorm.DB) error {
				// Lookup of changes by (column, newValue), e.g. all items created
				// for a given parent entity. newValue is TEXT, so the index needs
				// a prefix; 64 chars covers UUIDs. Large existing tables are indexed
				// beforehand (the /migrate lambda has a 30s timeout), so this is
				// a no-op when the index already exists.
				return alterChangesIndex(tx, true)
			},
			Rollback: func(tx *gorm.DB) error {
				return alterChangesIndex(tx, false)
			},
		},
	}
}

type indexSession interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

func alterChangesIndex(tx *gorm.DB, add bool) (err error) {
	if tx.Dialect().GetName() != "mysql" {
		return nil
	}
	ctx := context.Background()
	var session indexSession
	var conn *sql.Conn
	switch db := tx.CommonDB().(type) {
	case *sql.DB:
		conn, err = db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("acquire index migration connection: %w", err)
		}
		defer conn.Close()
		session = conn
	case *sql.Tx:
		session = db
	default:
		return fmt.Errorf("unsupported index migration connection: %T", db)
	}

	var saved uint64
	if err := session.QueryRowContext(ctx, "SELECT @@SESSION.lock_wait_timeout").Scan(&saved); err != nil {
		return fmt.Errorf("read index migration lock_wait_timeout: %w", err)
	}
	defer func() {
		if restoreErr := restoreIndexLockWaitTimeout(ctx, session, conn, saved); restoreErr != nil {
			if err == nil {
				err = restoreErr
			} else {
				err = fmt.Errorf("%w (session cleanup also failed: %v)", err, restoreErr)
			}
		}
	}()
	if _, err := session.ExecContext(ctx, "SET SESSION lock_wait_timeout = 5"); err != nil {
		return fmt.Errorf("set index migration lock_wait_timeout: %w", err)
	}

	table := gen.TableName("changelog_changes")
	exists, err := hasIndex(ctx, session, table, changesColumnNewValueIndex)
	if err != nil {
		return fmt.Errorf("check index %s: %w", changesColumnNewValueIndex, err)
	}
	if exists == add {
		return nil
	}
	statement := fmt.Sprintf("ALTER TABLE `%s` DROP INDEX `%s`, ALGORITHM=INPLACE, LOCK=NONE", table, changesColumnNewValueIndex)
	duplicateCode := uint16(1091)
	if add {
		statement = fmt.Sprintf("ALTER TABLE `%s` ADD INDEX `%s` (`column`, `newValue`(64), `logId`), ALGORITHM=INPLACE, LOCK=NONE", table, changesColumnNewValueIndex)
		duplicateCode = 1061
	}
	if _, err := session.ExecContext(ctx, statement); err != nil {
		// Match the pinned MySQL driver's error prefix without adding a direct
		// module dependency; preserve the original error on failure below.
		if strings.HasPrefix(err.Error(), fmt.Sprintf("Error %d:", duplicateCode)) {
			return nil
		}
		// A concurrent migration may have completed the requested change.
		if exists, checkErr := hasIndex(ctx, session, table, changesColumnNewValueIndex); checkErr == nil && exists == add {
			return nil
		}
		return fmt.Errorf("alter index %s: %w", changesColumnNewValueIndex, err)
	}
	return nil
}

func restoreIndexLockWaitTimeout(ctx context.Context, session indexSession, conn *sql.Conn, saved uint64) error {
	if _, err := session.ExecContext(ctx, fmt.Sprintf("SET SESSION lock_wait_timeout = %d", saved)); err != nil {
		if conn != nil {
			// Since Go 1.17, Raw returning ErrBadConn closes the physical connection.
			if discardErr := conn.Raw(func(interface{}) error { return driver.ErrBadConn }); errors.Is(discardErr, driver.ErrBadConn) {
				return nil
			} else {
				return fmt.Errorf("restore index migration lock_wait_timeout (discard failed: %v): %w", discardErr, err)
			}
		}
		return fmt.Errorf("restore index migration lock_wait_timeout: %w", err)
	}
	return nil
}

func hasIndex(ctx context.Context, session indexSession, table, index string) (bool, error) {
	var count int
	err := session.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?",
		table, index,
	).Scan(&count)
	return count > 0, err
}
