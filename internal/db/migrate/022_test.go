package migrate

import (
	"testing"
)

func TestMigrateChannelModelMetadataLegacyTable(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channel_models (
			id INTEGER PRIMARY KEY,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			input_token INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO channel_models (id, channel_id, name, input_token) VALUES (1, 10, 'gpt-legacy', 42)`,
	)
	for range 2 {
		if err := migrateChannelModelMetadata(db); err != nil {
			t.Fatalf("migrateChannelModelMetadata failed: %v", err)
		}
	}
	requireColumn(t, db, "channel_models", "max_context_tokens")
	requireColumn(t, db, "channel_models", "max_output_tokens")
	requireColumn(t, db, "channel_models", "capabilities")

	type channelModelRow struct {
		ID               int     // 主键。
		Name             string  // 模型名称。
		InputToken       int     // 保留的旧统计列。
		MaxContextTokens int     // 最大上下文窗口。
		MaxOutputTokens  int     // 最大输出 token 数。
		Capabilities     *string `gorm:"column:capabilities"` // 能力标记 JSON, 旧行应为 NULL。
	}
	rows := make([]channelModelRow, 0)
	if err := db.Table("channel_models").
		Select("id, name, input_token, max_context_tokens, max_output_tokens, capabilities").
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("query migrated channel_models failed: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("channel_models rows = %d, want 1", len(rows))
	}
	if rows[0].Name != "gpt-legacy" || rows[0].InputToken != 42 ||
		rows[0].MaxContextTokens != 0 || rows[0].MaxOutputTokens != 0 || rows[0].Capabilities != nil {
		t.Fatalf("legacy channel model row mismatch: %+v", rows[0])
	}

	if err := db.Exec(
		`INSERT INTO channel_models (id, channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, ?, ?, ?, ?, ?)`,
		2, 10, "gpt-new", 128000, 4096, `["vision"]`,
	).Error; err != nil {
		t.Fatalf("insert metadata row failed: %v", err)
	}
	var inserted channelModelRow
	if err := db.Table("channel_models").
		Select("id, name, max_context_tokens, max_output_tokens, capabilities").
		Where("id = ?", 2).
		First(&inserted).Error; err != nil {
		t.Fatalf("load inserted row failed: %v", err)
	}
	if inserted.MaxContextTokens != 128000 || inserted.MaxOutputTokens != 4096 ||
		inserted.Capabilities == nil || *inserted.Capabilities != `["vision"]` {
		t.Fatalf("inserted metadata row mismatch: %+v", inserted)
	}
}

func TestMigrateChannelModelMetadataExistingSchemaAndMissingTable(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateChannelModelMetadata(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channel_models (
			id INTEGER PRIMARY KEY,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			max_context_tokens INTEGER NOT NULL DEFAULT 0,
			max_output_tokens INTEGER NOT NULL DEFAULT 0,
			capabilities TEXT
		)`,
		`INSERT INTO channel_models (id, channel_id, name, max_context_tokens, max_output_tokens, capabilities)
			VALUES (1, 10, 'gpt-existing', 64000, 2048, '["tools"]')`,
	)
	for range 2 {
		if err := migrateChannelModelMetadata(db); err != nil {
			t.Fatalf("existing schema migration failed: %v", err)
		}
	}
	var contextTokens, outputTokens int
	var capabilities string
	if err := db.Raw(
		`SELECT max_context_tokens, max_output_tokens, capabilities FROM channel_models WHERE id = 1`,
	).Row().Scan(&contextTokens, &outputTokens, &capabilities); err != nil {
		t.Fatalf("scan existing row failed: %v", err)
	}
	if contextTokens != 64000 || outputTokens != 2048 || capabilities != `["tools"]` {
		t.Fatalf("existing row changed: context=%d output=%d capabilities=%q", contextTokens, outputTokens, capabilities)
	}
}
