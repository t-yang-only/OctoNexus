package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestMigrateChannelGrantsLegacyChannelKeysFallback(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	if err := db.AutoMigrate(&model.ChannelModel{}); err != nil {
		t.Fatalf("create channel_models failed: %v", err)
	}
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT, type TEXT)`,
		`INSERT INTO channels (id, name, type) VALUES (1, 'legacy-channel', 'openai')`,
		`INSERT INTO channel_models (id, channel_id, name) VALUES (1, 1, 'gpt-4o')`,
		`CREATE TABLE channel_keys (
			id INTEGER PRIMARY KEY,
			channel_id INTEGER,
			enabled NUMERIC,
			channel_key TEXT
		)`,
		`INSERT INTO channel_keys (id, channel_id, enabled, channel_key) VALUES
			(1, 1, 1, ''),
			(2, 1, 1, 'first-key'),
			(3, 1, 1, 'second-key')`,
		`CREATE TABLE "groups" (id INTEGER PRIMARY KEY, name TEXT)`,
		`INSERT INTO "groups" (id, name) VALUES (1, 'legacy-group')`,
		`CREATE TABLE group_items (
			id INTEGER PRIMARY KEY,
			group_id INTEGER NOT NULL,
			channel_model_id INTEGER NOT NULL,
			priority INTEGER NOT NULL
		)`,
		`INSERT INTO group_items (id, group_id, channel_model_id, priority) VALUES
			(1, 1, 1, 0),
			(2, 1, 999, 1)`,
	)

	if err := migrateChannelGrants(db); err != nil {
		t.Fatalf("migrateChannelGrants failed: %v", err)
	}

	requireColumn(t, db, "channel_keys", "name")
	requireColumn(t, db, "channel_keys", "key")
	requireNoColumn(t, db, "channel_keys", "channel_key")
	requireNoColumn(t, db, "channels", "type")
	requireNoColumn(t, db, "group_items", "channel_model_id")
	requireNoColumn(t, db, "groups", "active_item_id")

	type keyRow struct {
		ID        int
		ChannelID int    `gorm:"column:channel_id"`
		Name      string // 凭据名称。
		KeyValue  string `gorm:"column:key_value"` // 凭据值。
		Enabled   bool   // 是否启用。
	}
	keys := make([]keyRow, 0)
	if err := db.Raw(
		`SELECT id, channel_id, name, ` + quoteIdent(db, "key") + ` AS key_value, enabled FROM channel_keys ORDER BY id ASC`,
	).Scan(&keys).Error; err != nil {
		t.Fatalf("query migrated channel_keys failed: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("channel_keys rows = %d, want 1", len(keys))
	}
	if keys[0].ChannelID != 1 || keys[0].Name != "default" || keys[0].KeyValue != "first-key" || !keys[0].Enabled {
		t.Fatalf("migrated channel_key unexpected: %#v", keys[0])
	}

	type grantRow struct {
		ID             int // 授权主键。
		ChannelModelID int `gorm:"column:channel_model_id"`
		ChannelKeyID   int `gorm:"column:channel_key_id"`
		Protocols      int // 协议位。
	}
	grants := make([]grantRow, 0)
	if err := db.Table("channel_grants").
		Select("id, channel_model_id, channel_key_id, protocols").
		Find(&grants).Error; err != nil {
		t.Fatalf("query channel_grants failed: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("channel_grants rows = %d, want 1", len(grants))
	}
	if grants[0].ChannelModelID != 1 || grants[0].ChannelKeyID != keys[0].ID ||
		grants[0].Protocols != int(model.ProtocolOpenAIChatCompletion) {
		t.Fatalf("channel_grant unexpected: %#v", grants[0])
	}

	type groupItemRow struct {
		ID             int // 分组项主键。
		GroupID        int `gorm:"column:group_id"`
		ChannelGrantID int `gorm:"column:channel_grant_id"`
		Priority       int // 顺序。
	}
	items := make([]groupItemRow, 0)
	if err := db.Table("group_items").
		Select("id, group_id, channel_grant_id, priority").
		Order("id ASC").
		Find(&items).Error; err != nil {
		t.Fatalf("query group_items failed: %v", err)
	}
	if len(items) != 1 || items[0].ID != 1 || items[0].GroupID != 1 ||
		items[0].ChannelGrantID != grants[0].ID || items[0].Priority != 0 {
		t.Fatalf("migrated group_items unexpected: %#v", items)
	}

	// 已迁移库重复调用直接跳过，数据保持不变。
	if err := migrateChannelGrants(db); err != nil {
		t.Fatalf("repeat migrateChannelGrants failed: %v", err)
	}
	var keyCount int64
	if err := db.Table("channel_keys").Count(&keyCount).Error; err != nil {
		t.Fatalf("count channel_keys failed: %v", err)
	}
	if keyCount != 1 {
		t.Fatalf("channel_keys count after repeat = %d, want 1", keyCount)
	}
}

func TestMigrateChannelGrantsPrefersChannelKeyWhenPresent(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	if err := db.AutoMigrate(&model.ChannelModel{}); err != nil {
		t.Fatalf("create channel_models failed: %v", err)
	}
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT, type TEXT, "key" TEXT)`,
		`INSERT INTO channels (id, name, type, "key") VALUES (1, 'legacy-channel', 'openai', 'channel-level-key')`,
		`INSERT INTO channel_models (id, channel_id, name) VALUES (1, 1, 'gpt-4o')`,
		`CREATE TABLE channel_keys (id INTEGER PRIMARY KEY, channel_id INTEGER, enabled NUMERIC, channel_key TEXT)`,
		`INSERT INTO channel_keys (id, channel_id, enabled, channel_key) VALUES (1, 1, 1, 'legacy-table-key')`,
	)

	if err := migrateChannelGrants(db); err != nil {
		t.Fatalf("migrateChannelGrants failed: %v", err)
	}
	requireNoColumn(t, db, "channels", "key")
	requireNoColumn(t, db, "channels", "type")

	type keyRow struct {
		Name     string
		KeyValue string `gorm:"column:key_value"`
	}
	var key keyRow
	if err := db.Raw(
		`SELECT name, ` + quoteIdent(db, "key") + ` AS key_value FROM channel_keys WHERE channel_id = 1`,
	).Scan(&key).Error; err != nil {
		t.Fatalf("query channel_keys failed: %v", err)
	}
	if key.Name != "default" || key.KeyValue != "channel-level-key" {
		t.Fatalf("channel key should prefer channels.key, got %#v", key)
	}
}

func TestMigrateChannelGrantsAlreadyNewSchemaIsNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE channel_keys (
			id INTEGER PRIMARY KEY,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			"key" TEXT NOT NULL,
			enabled NUMERIC
		)`,
		`INSERT INTO channel_keys (id, channel_id, name, "key", enabled) VALUES (1, 1, 'default', 'keep-key', 1)`,
	)
	if err := migrateChannelGrants(db); err != nil {
		t.Fatalf("migrateChannelGrants on new schema failed: %v", err)
	}
	type keyRow struct {
		KeyValue string `gorm:"column:key_value"`
	}
	var key keyRow
	if err := db.Raw(`SELECT ` + quoteIdent(db, "key") + ` AS key_value FROM channel_keys WHERE id = 1`).Scan(&key).Error; err != nil {
		t.Fatalf("query channel_keys failed: %v", err)
	}
	if key.KeyValue != "keep-key" {
		t.Fatalf("already-new channel_keys changed to %q", key.KeyValue)
	}
}
