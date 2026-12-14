package src

import (
	"fmt"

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
				if tx.Dialect().GetName() != "mysql" {
					return nil
				}
				table := gen.TableName("changelog_changes")
				exists, err := hasIndex(tx, table, changesColumnNewValueIndex)
				if err != nil || exists {
					return err
				}
				return tx.Exec(fmt.Sprintf(
					"ALTER TABLE `%s` ADD INDEX `%s` (`column`, `newValue`(64), `logId`), ALGORITHM=INPLACE, LOCK=NONE",
					table, changesColumnNewValueIndex,
				)).Error
			},
			Rollback: func(tx *gorm.DB) error {
				if tx.Dialect().GetName() != "mysql" {
					return nil
				}
				table := gen.TableName("changelog_changes")
				exists, err := hasIndex(tx, table, changesColumnNewValueIndex)
				if err != nil || !exists {
					return err
				}
				return tx.Exec(fmt.Sprintf(
					"ALTER TABLE `%s` DROP INDEX `%s`, ALGORITHM=INPLACE, LOCK=NONE",
					table, changesColumnNewValueIndex,
				)).Error
			},
		},
	}
}

func hasIndex(tx *gorm.DB, table, index string) (bool, error) {
	var count int
	err := tx.Raw(
		"SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?",
		table, index,
	).Row().Scan(&count)
	return count > 0, err
}
