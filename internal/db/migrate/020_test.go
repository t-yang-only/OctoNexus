package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestMigrateNestedGroupReferencesLegacySchema(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db failed: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	mustExecStatements(t, db,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE)`,
		`CREATE TABLE channel_grants (id INTEGER PRIMARY KEY AUTOINCREMENT)`,
		`CREATE TABLE group_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			channel_grant_id INTEGER NOT NULL,
			priority INTEGER NOT NULL,
			CONSTRAINT fk_group_items_channel_grant FOREIGN KEY (channel_grant_id) REFERENCES channel_grants(id) ON DELETE CASCADE,
			CONSTRAINT fk_groups_items FOREIGN KEY (group_id) REFERENCES groups(id) ON DELETE CASCADE
		)`,
		`CREATE UNIQUE INDEX idx_group_grant ON group_items(group_id, channel_grant_id)`,
		`INSERT INTO groups (id, name) VALUES (1, 'parent')`,
		`INSERT INTO channel_grants (id) VALUES (10)`,
		`INSERT INTO group_items (id, group_id, channel_grant_id, priority) VALUES (100, 1, 10, 1)`,
	)
	for range 2 {
		if err := migrateNestedGroupReferences(db); err != nil {
			t.Fatalf("migrateNestedGroupReferences failed: %v", err)
		}
	}

	requireColumn(t, db, "group_items", "child_group_id")
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_grant", []string{"group_id", "channel_grant_id"})
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_items_child_group_id", []string{"child_group_id"})
	unique, err := indexIsUnique(db, "group_items", "idx_group_grant")
	if err != nil {
		t.Fatalf("indexIsUnique failed: %v", err)
	}
	if unique {
		t.Fatalf("idx_group_grant should be non-unique after migration")
	}
	hasGrantFK, err := sqliteHasForeignKey(db, "group_items", "channel_grants")
	if err != nil {
		t.Fatalf("inspect grant foreign key failed: %v", err)
	}
	if hasGrantFK {
		t.Fatalf("group_items should no longer reference channel_grants")
	}
	hasGroupFK, err := sqliteHasForeignKey(db, "group_items", "groups")
	if err != nil {
		t.Fatalf("inspect group foreign key failed: %v", err)
	}
	if !hasGroupFK {
		t.Fatalf("group_items should keep foreign key to groups")
	}

	type legacyRow struct {
		ID             int  // 主键。
		GroupID        int  // 所属分组。
		ChannelGrantID int  // 渠道授权。
		ChildGroupID   *int // 子分组。
		Priority       int  // 优先级。
	}
	rows := make([]legacyRow, 0)
	if err := db.Table("group_items").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("query migrated group_items failed: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != 100 || rows[0].GroupID != 1 || rows[0].ChannelGrantID != 10 || rows[0].ChildGroupID != nil || rows[0].Priority != 1 {
		t.Fatalf("legacy group item changed after migration: %+v", rows)
	}

	// 开启外键后, channel_grant_id=0 的子分组引用与同分组多项应可写入, 证明旧唯一索引与外键均已移除。
	mustExecStatements(t, db,
		`PRAGMA foreign_keys = ON`,
		`INSERT INTO group_items (id, group_id, channel_grant_id, child_group_id, priority) VALUES (101, 1, 0, 2, 2)`,
		`INSERT INTO group_items (id, group_id, channel_grant_id, child_group_id, priority) VALUES (102, 1, 0, 3, 3)`,
	)
}

func TestMigrateNestedGroupReferencesFreshSchemaNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	if err := db.AutoMigrate(&model.Group{}, &model.GroupItem{}); err != nil {
		t.Fatalf("AutoMigrate fresh schema failed: %v", err)
	}
	requireColumn(t, db, "group_items", "child_group_id")
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_grant", []string{"group_id", "channel_grant_id"})
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_items_child_group_id", []string{"child_group_id"})
	unique, err := indexIsUnique(db, "group_items", "idx_group_grant")
	if err != nil {
		t.Fatalf("indexIsUnique failed: %v", err)
	}
	if unique {
		t.Fatalf("fresh idx_group_grant should be non-unique")
	}
	hasGrantFK, err := sqliteHasForeignKey(db, "group_items", "channel_grants")
	if err != nil {
		t.Fatalf("inspect grant foreign key failed: %v", err)
	}
	if hasGrantFK {
		t.Fatalf("fresh group_items should not declare channel grant foreign key")
	}

	var before string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'group_items'").Scan(&before).Error; err != nil {
		t.Fatalf("read fresh schema failed: %v", err)
	}
	for range 2 {
		if err := migrateNestedGroupReferences(db); err != nil {
			t.Fatalf("migrateNestedGroupReferences on fresh schema failed: %v", err)
		}
	}
	var after string
	if err := db.Raw("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'group_items'").Scan(&after).Error; err != nil {
		t.Fatalf("read schema after migration failed: %v", err)
	}
	if before != after {
		t.Fatalf("fresh schema changed by migration:\nbefore=%s\nafter=%s", before, after)
	}
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_grant", []string{"group_id", "channel_grant_id"})
	requireSQLiteIndexColumns(t, db, "group_items", "idx_group_items_child_group_id", []string{"child_group_id"})
}

func TestMigrateNestedGroupReferencesMissingTable(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateNestedGroupReferences(db); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}
	if db.Migrator().HasTable("group_items") {
		t.Fatalf("migration should not create group_items on empty db")
	}
}
