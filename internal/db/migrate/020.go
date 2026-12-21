package migrate

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const (
	legacyGroupGrantIndexName   = "idx_group_grant"                // 分组项旧复合索引名, 旧库上带唯一约束。
	groupItemChildGroupIndex    = "idx_group_items_child_group_id" // 子分组引用列索引, 与 GORM index 标签一致。
	legacyGroupItemGrantFKName  = "fk_group_items_channel_grant"   // 渠道授权外键旧名, 子分组引用存入 0 后必须移除。
	groupItemsTableName         = "group_items"                    // 分组成员表名。
	sqliteRebuiltGroupItemsName = "group_items__nested_rebuild"    // SQLite 重建分组成员表时的临时表名。
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 20,
		Up:      migrateNestedGroupReferences,
	})
}

// migrateNestedGroupReferences 为嵌套分组补齐表结构:
//   - group_items 新增可空的 child_group_id 列;
//   - 移除 channel_grant_id 上的旧外键, 使子分组引用可以把 channel_grant_id 存为 0;
//   - 把 (group_id, channel_grant_id) 上的唯一索引改为非唯一索引, 并补上 child_group_id 索引。
//
// 全新库经 AutoMigrate 后已是目标结构, 迁移不会产生变更; 各步骤都先探测再执行, 可重复运行。
func migrateNestedGroupReferences(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable(groupItemsTableName) {
		return nil
	}
	if _, err := ensurePhysicalColumn(db, groupItemsTableName, "child_group_id", nullableIntegerColumnDefinition(db)); err != nil {
		return err
	}
	if err := dropLegacyGroupItemGrantForeignKey(db); err != nil {
		return err
	}
	unique, err := indexIsUnique(db, groupItemsTableName, legacyGroupGrantIndexName)
	if err != nil {
		return err
	}
	if unique {
		if err := dropIndexIfExists(db, groupItemsTableName, legacyGroupGrantIndexName); err != nil {
			return err
		}
	}
	if err := ensureIndex(db, groupItemsTableName, legacyGroupGrantIndexName, false, "group_id", "channel_grant_id"); err != nil {
		return err
	}
	if err := ensureIndex(db, groupItemsTableName, groupItemChildGroupIndex, false, "child_group_id"); err != nil {
		return err
	}
	return nil
}

// nullableIntegerColumnDefinition 返回可空整数列定义, SQLite 使用 INTEGER, 其余方言使用 BIGINT。
func nullableIntegerColumnDefinition(db *gorm.DB) string {
	if db.Dialector.Name() == "sqlite" {
		return "INTEGER"
	}
	return "BIGINT"
}

// indexIsUnique 按方言判断指定索引是否存在且为唯一索引。
func indexIsUnique(db *gorm.DB, table, index string) (bool, error) {
	var count int64
	var err error
	switch db.Dialector.Name() {
	case "sqlite":
		var definition string
		err = db.Raw(
			"SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name = ?",
			table, index,
		).Scan(&definition).Error
		if err != nil {
			return false, fmt.Errorf("failed to inspect index %s on %s: %w", index, table, err)
		}
		return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(definition)), "CREATE UNIQUE INDEX"), nil
	case "mysql":
		err = db.Raw(
			"SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ? AND non_unique = 0",
			table, index,
		).Scan(&count).Error
	case "postgres":
		err = db.Raw(
			`SELECT COUNT(*) FROM pg_index i
				JOIN pg_class c ON c.oid = i.indexrelid
				JOIN pg_class t ON t.oid = i.indrelid
				JOIN pg_namespace n ON n.oid = t.relnamespace
				WHERE n.nspname = current_schema() AND t.relname = ? AND c.relname = ? AND i.indisunique`,
			table, index,
		).Scan(&count).Error
	default:
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect index %s on %s: %w", index, table, err)
	}
	return count > 0, nil
}

// dropLegacyGroupItemGrantForeignKey 移除 group_items.channel_grant_id 指向 channel_grants 的旧外键。
// 子分组引用把 channel_grant_id 写为 0, 保留外键会让其无法落库; 授权删除时的分组成员清理由 op 显式完成。
func dropLegacyGroupItemGrantForeignKey(db *gorm.DB) error {
	switch db.Dialector.Name() {
	case "sqlite":
		hasForeignKey, err := sqliteHasForeignKey(db, groupItemsTableName, "channel_grants")
		if err != nil {
			return err
		}
		if !hasForeignKey {
			return nil
		}
		return rebuildSQLiteGroupItemsWithoutGrantFK(db)
	case "mysql":
		exists, err := foreignKeyExists(db, groupItemsTableName, legacyGroupItemGrantFKName)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		statement := fmt.Sprintf(
			"ALTER TABLE %s DROP FOREIGN KEY %s",
			quoteIdent(db, groupItemsTableName),
			quoteIdent(db, legacyGroupItemGrantFKName),
		)
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("failed to drop foreign key %s on %s: %w", legacyGroupItemGrantFKName, groupItemsTableName, err)
		}
		return nil
	case "postgres":
		exists, err := foreignKeyExists(db, groupItemsTableName, legacyGroupItemGrantFKName)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		statement := fmt.Sprintf(
			"ALTER TABLE %s DROP CONSTRAINT %s",
			quoteIdent(db, groupItemsTableName),
			quoteIdent(db, legacyGroupItemGrantFKName),
		)
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("failed to drop foreign key %s on %s: %w", legacyGroupItemGrantFKName, groupItemsTableName, err)
		}
		return nil
	default:
		return nil
	}
}

// foreignKeyExists 在 MySQL/PostgreSQL 上查询指定外键约束是否存在。
func foreignKeyExists(db *gorm.DB, table, constraint string) (bool, error) {
	var count int64
	var err error
	switch db.Dialector.Name() {
	case "mysql":
		err = db.Raw(
			"SELECT COUNT(*) FROM information_schema.table_constraints WHERE table_schema = DATABASE() AND table_name = ? AND constraint_name = ? AND constraint_type = 'FOREIGN KEY'",
			table, constraint,
		).Scan(&count).Error
	case "postgres":
		err = db.Raw(
			"SELECT COUNT(*) FROM information_schema.table_constraints WHERE table_schema = current_schema() AND table_name = ? AND constraint_name = ? AND constraint_type = 'FOREIGN KEY'",
			table, constraint,
		).Scan(&count).Error
	default:
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect foreign key %s on %s: %w", constraint, table, err)
	}
	return count > 0, nil
}

type sqliteForeignKeyRow struct {
	Table string `gorm:"column:table"` // 被引用的表名。
	From  string `gorm:"column:from"`  // 当前表的外键列。
	To    string `gorm:"column:to"`    // 被引用的列。
}

// sqliteHasForeignKey 查询 SQLite 表定义中是否仍有指向 refTable 的外键。
func sqliteHasForeignKey(db *gorm.DB, table, refTable string) (bool, error) {
	rows := make([]sqliteForeignKeyRow, 0)
	statement := fmt.Sprintf("PRAGMA foreign_key_list(%s)", quoteIdent(db, table))
	if err := db.Raw(statement).Scan(&rows).Error; err != nil {
		return false, fmt.Errorf("failed to inspect foreign keys on %s: %w", table, err)
	}
	for _, row := range rows {
		if strings.EqualFold(row.Table, refTable) {
			return true, nil
		}
	}
	return false, nil
}

// rebuildSQLiteGroupItemsWithoutGrantFK 通过重建表移除 SQLite 上无法单独 DROP 的外键。
// 只替换子表 group_items, 不触碰被引用的父表, 因此开启 foreign_keys 时也不会触发父表级联删除。
func rebuildSQLiteGroupItemsWithoutGrantFK(db *gorm.DB) error {
	createStatement := fmt.Sprintf(
		"CREATE TABLE %s ("+
			"%s integer PRIMARY KEY AUTOINCREMENT,"+
			"%s integer NOT NULL,"+
			"%s integer NOT NULL DEFAULT 0,"+
			"%s integer,"+
			"%s integer NOT NULL,"+
			"CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s) ON DELETE CASCADE"+
			")",
		quoteIdent(db, sqliteRebuiltGroupItemsName),
		quoteIdent(db, "id"),
		quoteIdent(db, "group_id"),
		quoteIdent(db, "channel_grant_id"),
		quoteIdent(db, "child_group_id"),
		quoteIdent(db, "priority"),
		quoteIdent(db, "fk_groups_items"),
		quoteIdent(db, "group_id"),
		quoteIdent(db, "groups"),
		quoteIdent(db, "id"),
	)
	columns := []string{"id", "group_id", "channel_grant_id", "child_group_id", "priority"}
	quotedColumns := make([]string, 0, len(columns))
	for _, column := range columns {
		quotedColumns = append(quotedColumns, quoteIdent(db, column))
	}
	columnList := strings.Join(quotedColumns, ", ")
	copyStatement := fmt.Sprintf(
		"INSERT INTO %s (%s) SELECT %s FROM %s",
		quoteIdent(db, sqliteRebuiltGroupItemsName),
		columnList,
		columnList,
		quoteIdent(db, groupItemsTableName),
	)
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DROP TABLE IF EXISTS " + quoteIdent(db, sqliteRebuiltGroupItemsName)).Error; err != nil {
			return fmt.Errorf("failed to clean rebuilt group_items table: %w", err)
		}
		if err := tx.Exec(createStatement).Error; err != nil {
			return fmt.Errorf("failed to create rebuilt group_items table: %w", err)
		}
		if err := tx.Exec(copyStatement).Error; err != nil {
			return fmt.Errorf("failed to copy group_items rows: %w", err)
		}
		if err := tx.Exec("DROP TABLE " + quoteIdent(db, groupItemsTableName)).Error; err != nil {
			return fmt.Errorf("failed to drop legacy group_items table: %w", err)
		}
		renameStatement := fmt.Sprintf(
			"ALTER TABLE %s RENAME TO %s",
			quoteIdent(db, sqliteRebuiltGroupItemsName),
			quoteIdent(db, groupItemsTableName),
		)
		if err := tx.Exec(renameStatement).Error; err != nil {
			return fmt.Errorf("failed to rename rebuilt group_items table: %w", err)
		}
		return nil
	})
}
