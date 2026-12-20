package migrate_test

import (
	"path/filepath"
	"strings"
	"testing"

	appdb "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// TestInitDBUpgradeFromV0928SQLite 构造 v0.9.28 形态的 SQLite 库，
// 通过正式 db.InitDB 路径验证 #361 两个修复点与 013-019 迁移可完整执行。
// 覆盖说明: 本测试在当前分支的官方 AutoMigrate 模型集合上跑完整 InitDB
// (未包含后续分支新增的 Site*/RequestLog 模型，这些表的迁移由各自单测覆盖)。
func TestInitDBUpgradeFromV0928SQLite(t *testing.T) {
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "v0928.db"))
	seed, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open seed sqlite failed: %v", err)
	}
	// DDL 按 GORM SQLite 实际生成格式（单行、反引号）构造，保证 SQLite 表重建解析列完整。
	seedStatements := []string{
		"CREATE TABLE `users` (`id` integer PRIMARY KEY AUTOINCREMENT,`username` text UNIQUE,`password` text NOT NULL)",
		"CREATE TABLE `channels` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`type` integer,`enabled` numeric DEFAULT true,`base_urls` text,`model` text,`custom_model` text,`proxy` numeric DEFAULT false,`auto_sync` numeric DEFAULT false,`auto_group` integer DEFAULT 0,`custom_header` text,`param_override` text,`channel_proxy` text,`match_regex` text,CONSTRAINT `uni_channels_name` UNIQUE (`name`))",
		"CREATE TABLE `channel_keys` (`id` integer PRIMARY KEY AUTOINCREMENT,`channel_id` integer,`enabled` numeric DEFAULT true,`channel_key` text,`status_code` integer,`last_use_time_stamp` integer,`total_cost` real,`remark` text)",
		"CREATE TABLE `groups` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`mode` integer NOT NULL,`match_regex` text,`first_token_time_out` integer,`session_keep_time` integer,CONSTRAINT `uni_groups_name` UNIQUE (`name`))",
		"CREATE TABLE `group_items` (`id` integer PRIMARY KEY AUTOINCREMENT,`group_id` integer NOT NULL,`channel_id` integer NOT NULL,`model_name` text NOT NULL,`priority` integer,`weight` integer)",
		"CREATE UNIQUE INDEX `idx_group_channel_model` ON `group_items`(`group_id`,`channel_id`,`model_name`)",
		"CREATE TABLE `llm_infos` (`name` text PRIMARY KEY NOT NULL,`input` real,`output` real,`cache_read` real,`cache_write` real)",
		"CREATE TABLE `api_keys` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`api_key` text NOT NULL,`enabled` numeric DEFAULT true,`expire_at` integer,`max_cost` real,`supported_models` text)",
		"CREATE TABLE `settings` (`key` text PRIMARY KEY,`value` text NOT NULL)",
		"CREATE TABLE `stats_totals` (`id` integer PRIMARY KEY AUTOINCREMENT,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `stats_dailies` (`date` text PRIMARY KEY,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `stats_hourlies` (`hour` integer PRIMARY KEY,`date` text NOT NULL,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `stats_models` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`channel_id` integer NOT NULL,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `stats_channels` (`channel_id` integer PRIMARY KEY,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `stats_api_keys` (`api_key_id` integer PRIMARY KEY,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
		"CREATE TABLE `relay_logs` (`id` integer PRIMARY KEY AUTOINCREMENT,`error` text)",
		"CREATE TABLE `migration_records` (`version` integer PRIMARY KEY,`status` integer)",
		`INSERT INTO migration_records (version, status) VALUES (1, 1), (2, 1)`,
		`INSERT INTO channels (
			id, name, type, enabled, base_urls, model, custom_model, proxy,
			auto_sync, auto_group, custom_header, param_override, channel_proxy, match_regex
		) VALUES
			(1, 'legacy-channel-openai', 0, 1, '[{"url":"https://example.invalid/v1","delay":0}]', 'gpt-4o,claude-3-5-sonnet', '', 0, 1, 1, '[]', NULL, NULL, NULL),
			(2, 'legacy-channel-anthropic', 2, 1, '[{"url":"https://example.invalid/anthropic","delay":0}]', 'claude-3-5-sonnet', 'legacy-custom-model', 0, 0, 0, '[]', NULL, NULL, NULL)`,
		`INSERT INTO channel_keys (id, channel_id, enabled, channel_key, status_code, last_use_time_stamp, total_cost, remark) VALUES
			(1, 1, 1, '', 0, 0, 0, ''),
			(2, 1, 1, 'test-legacy-key-1', 0, 0, 0, ''),
			(3, 1, 0, 'test-legacy-key-2', 0, 0, 0, ''),
			(4, 2, 1, 'test-legacy-key-3', 0, 0, 0, '')`,
		`INSERT INTO "groups" (id, name, mode, match_regex, first_token_time_out, session_keep_time) VALUES
			(1, 'legacy-group', 1, '^legacy-', 30, 0)`,
		`INSERT INTO group_items (id, group_id, channel_id, model_name, priority, weight) VALUES
			(1, 1, 1, 'gpt-4o', 0, 1),
			(2, 1, 1, 'claude-3-5-sonnet', 1, 1)`,
		`INSERT INTO llm_infos (name, input, output, cache_read, cache_write) VALUES ('gpt-4o', 1, 2, 0, 0)`,
		`INSERT INTO api_keys (id, name, api_key, enabled, expire_at, max_cost, supported_models) VALUES
			(1, 'legacy-key', 'test-api-key-placeholder', 1, 0, 5.5, 'gpt-4o,claude-3-5-sonnet')`,
		`INSERT INTO settings ("key", "value") VALUES ('relay_log_keep_period', '7')`,
		`INSERT INTO stats_channels (channel_id, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES
			(1, 1234, 5678, 1.25, 2.5, 99, 3, 1)`,
	}
	for _, statement := range seedStatements {
		if err := seed.Exec(statement).Error; err != nil {
			t.Fatalf("seed v0.9.28 fixture failed: %v\nSQL: %s", err, statement)
		}
	}
	seedSQL, err := seed.DB()
	if err != nil {
		t.Fatalf("get seed sql db failed: %v", err)
	}
	if err := seedSQL.Close(); err != nil {
		t.Fatalf("close seed sql db failed: %v", err)
	}

	if err := appdb.InitDB("sqlite", path, false); err != nil {
		_ = appdb.Close()
		t.Fatalf("InitDB upgrade from v0.9.28 failed: %v", err)
	}
	conn := appdb.GetDB()
	t.Cleanup(func() {
		_ = appdb.Close()
	})

	requireColumn := func(table, column string) {
		t.Helper()
		if !hasColumnForTest(conn, table, column) {
			t.Fatalf("expected column %s.%s to exist after upgrade", table, column)
		}
	}
	requireNoColumn := func(table, column string) {
		t.Helper()
		if hasColumnForTest(conn, table, column) {
			t.Fatalf("expected legacy column %s.%s to be absent after upgrade", table, column)
		}
	}

	// #361: 旧 channel_keys 已被新模型表替换，旧凭据回填到默认凭据行。
	for _, column := range []string{"name", "key"} {
		requireColumn("channel_keys", column)
	}
	requireNoColumn("channel_keys", "channel_key")
	type keyRow struct {
		ID        int
		ChannelID int    `gorm:"column:channel_id"`
		Name      string // 凭据名。
		KeyValue  string `gorm:"column:key_value"` // 凭据值。
		Enabled   bool   // 是否启用。
	}
	keys := make([]keyRow, 0)
	if err := conn.Raw(
		`SELECT id, channel_id, name, "key" AS key_value, enabled FROM channel_keys ORDER BY channel_id ASC`,
	).Scan(&keys).Error; err != nil {
		t.Fatalf("query upgraded channel_keys failed: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("channel_keys rows = %d, want 2", len(keys))
	}
	if keys[0].ChannelID != 1 || keys[0].Name != "default" || keys[0].KeyValue != "test-legacy-key-1" || !keys[0].Enabled {
		t.Fatalf("channel 1 default key unexpected: %#v", keys[0])
	}
	if keys[1].ChannelID != 2 || keys[1].Name != "default" || keys[1].KeyValue != "test-legacy-key-3" || !keys[1].Enabled {
		t.Fatalf("channel 2 default key unexpected: %#v", keys[1])
	}

	// channels 旧列清理、新列与内嵌统计保留，base_urls 已迁移到 base_url，auto_group 由 015 补回。
	for _, column := range []string{"type", "key", "base_urls", "auto_sync", "model", "custom_model"} {
		requireNoColumn("channels", column)
	}
	for _, column := range []string{
		"base_url", "dialect", "openai_chat_completion_path",
		"openai_response_path", "anthropic_message_path", "auto_group",
	} {
		requireColumn("channels", column)
	}
	type channelRow struct {
		ID             int
		Name           string
		BaseURL        string `gorm:"column:base_url"`
		Enabled        bool
		AutoGroup      int     `gorm:"column:auto_group"`
		InputToken     int64   `gorm:"column:input_token"`
		OutputToken    int64   `gorm:"column:output_token"`
		InputCost      float64 `gorm:"column:input_cost"`
		OutputCost     float64 `gorm:"column:output_cost"`
		WaitTime       int64   `gorm:"column:wait_time"`
		RequestSuccess int64   `gorm:"column:request_success"`
		RequestFailed  int64   `gorm:"column:request_failed"`
	}
	channelRows := make([]channelRow, 0)
	if err := conn.Table("channels").Order("id ASC").Find(&channelRows).Error; err != nil {
		t.Fatalf("query upgraded channels failed: %v", err)
	}
	if len(channelRows) != 2 {
		t.Fatalf("channels rows = %d, want 2", len(channelRows))
	}
	if channelRows[0].BaseURL != "https://example.invalid/v1" || !channelRows[0].Enabled ||
		channelRows[0].AutoGroup != 0 || channelRows[0].InputToken != 1234 ||
		channelRows[0].OutputToken != 5678 || channelRows[0].InputCost != 1.25 ||
		channelRows[0].OutputCost != 2.5 || channelRows[0].WaitTime != 99 ||
		channelRows[0].RequestSuccess != 3 || channelRows[0].RequestFailed != 1 {
		t.Fatalf("channel 1 after upgrade unexpected: %#v", channelRows[0])
	}
	if channelRows[1].BaseURL != "https://example.invalid/anthropic" || !channelRows[1].Enabled ||
		channelRows[1].AutoGroup != 0 {
		t.Fatalf("channel 2 after upgrade unexpected: %#v", channelRows[1])
	}

	// channel_models 由旧 model/custom_model 生成，source 列被 011 删除。
	requireNoColumn("channel_models", "source")
	type modelRow struct {
		ID        int    // 渠道模型主键。
		ChannelID int    `gorm:"column:channel_id"`
		Name      string // 模型名称。
	}
	modelRows := make([]modelRow, 0)
	if err := conn.Table("channel_models").Select("id, channel_id, name").Order("id ASC").Find(&modelRows).Error; err != nil {
		t.Fatalf("query channel_models failed: %v", err)
	}
	if len(modelRows) != 4 {
		t.Fatalf("channel_models rows = %d, want 4", len(modelRows))
	}
	modelsByChannel := map[int]map[string]bool{}
	for _, row := range modelRows {
		if modelsByChannel[row.ChannelID] == nil {
			modelsByChannel[row.ChannelID] = map[string]bool{}
		}
		modelsByChannel[row.ChannelID][row.Name] = true
	}
	for _, name := range []string{"gpt-4o", "claude-3-5-sonnet"} {
		if !modelsByChannel[1][name] {
			t.Fatalf("channel 1 missing model %s after upgrade: %#v", name, modelRows)
		}
	}
	for _, name := range []string{"claude-3-5-sonnet", "legacy-custom-model"} {
		if !modelsByChannel[2][name] {
			t.Fatalf("channel 2 missing model %s after upgrade: %#v", name, modelRows)
		}
	}

	// channel_grants 为每个模型与默认凭据建立授权，协议位按旧渠道类型映射。
	type grantRow struct {
		ID             int    // 授权主键。
		ChannelModelID int    `gorm:"column:channel_model_id"`
		ChannelKeyID   int    `gorm:"column:channel_key_id"`
		Protocols      int    // 协议位掩码。
		ModelChannelID int    `gorm:"column:model_channel_id"`
		ModelName      string `gorm:"column:model_name"`
		KeyChannelID   int    `gorm:"column:key_channel_id"`
		KeyName        string `gorm:"column:key_name"`
	}
	grantRows := make([]grantRow, 0)
	if err := conn.Raw(`
		SELECT g.id, g.channel_model_id, g.channel_key_id, g.protocols,
			cm.channel_id AS model_channel_id, cm.name AS model_name,
			ck.channel_id AS key_channel_id, ck.name AS key_name
		FROM channel_grants g
		JOIN channel_models cm ON cm.id = g.channel_model_id
		JOIN channel_keys ck ON ck.id = g.channel_key_id
		ORDER BY g.id ASC`,
	).Scan(&grantRows).Error; err != nil {
		t.Fatalf("query channel_grants failed: %v", err)
	}
	if len(grantRows) != 4 {
		t.Fatalf("channel_grants rows = %d, want 4", len(grantRows))
	}
	for _, row := range grantRows {
		if row.ModelChannelID != row.KeyChannelID || row.KeyName != "default" {
			t.Fatalf("channel_grant channel/key mismatch: %#v", row)
		}
		wantProtocol := int(model.ProtocolOpenAIChatCompletion)
		if row.ModelChannelID == 2 {
			wantProtocol = int(model.ProtocolAnthropicMessage)
		}
		if row.Protocols != wantProtocol {
			t.Fatalf("channel_grant %d protocols = %d, want %d", row.ID, row.Protocols, wantProtocol)
		}
	}

	// group_items 改为引用 channel_grant_id，原有主键与优先级保留。
	requireNoColumn("group_items", "channel_model_id")
	requireColumn("group_items", "channel_grant_id")
	type groupItemRow struct {
		ID             int // 分组项主键。
		GroupID        int `gorm:"column:group_id"`
		ChannelGrantID int `gorm:"column:channel_grant_id"`
		Priority       int // 顺序。
	}
	groupItems := make([]groupItemRow, 0)
	if err := conn.Table("group_items").Select("id, group_id, channel_grant_id, priority").Order("id ASC").Find(&groupItems).Error; err != nil {
		t.Fatalf("query group_items failed: %v", err)
	}
	if len(groupItems) != 2 {
		t.Fatalf("group_items rows = %d, want 2", len(groupItems))
	}
	grantIDSet := map[int]bool{}
	for _, grant := range grantRows {
		grantIDSet[grant.ID] = true
	}
	for i, want := range []struct {
		id       int
		priority int
	}{{1, 0}, {2, 1}} {
		if groupItems[i].ID != want.id || groupItems[i].GroupID != 1 ||
			groupItems[i].Priority != want.priority || !grantIDSet[groupItems[i].ChannelGrantID] {
			t.Fatalf("group_item %d unexpected: %#v", i, groupItems[i])
		}
	}

	// #361: groups 无 active_item_id 不再导致 008/011 报错；011 后由 AutoMigrate 补列。
	// 006 删除 match_regex 后由 015 补回默认空串。
	requireColumn("groups", "active_item_id")
	requireColumn("groups", "match_regex")
	type groupRow struct {
		ID           int
		Name         string
		MatchRegex   string `gorm:"column:match_regex"`
		ActiveItemID int    `gorm:"column:active_item_id"`
	}
	var group groupRow
	if err := conn.Table("groups").Select("id, name, match_regex, active_item_id").Where("id = 1").Take(&group).Error; err != nil {
		t.Fatalf("query upgraded group failed: %v", err)
	}
	if group.Name != "legacy-group" || group.MatchRegex != "" || group.ActiveItemID != 0 {
		t.Fatalf("upgraded group unexpected: %#v", group)
	}

	// 012 将 supported_models 由逗号串改写为 JSON 数组，价格上限保持原值。
	type apiKeyRow struct {
		SupportedModels string  `gorm:"column:supported_models"`
		MaxCost         float64 `gorm:"column:max_cost"`
	}
	var apiKey apiKeyRow
	if err := conn.Table("api_keys").Select("supported_models, max_cost").Where("id = 1").Take(&apiKey).Error; err != nil {
		t.Fatalf("query upgraded api_key failed: %v", err)
	}
	if apiKey.SupportedModels != `["gpt-4o","claude-3-5-sonnet"]` || apiKey.MaxCost != 5.5 {
		t.Fatalf("upgraded api_key unexpected: %#v", apiKey)
	}

	// 013 补默认日志保留天数；009 删除 relay_logs；008 删除旧统计表；官方价格表保留。
	var retentionRows []struct {
		Value string `gorm:"column:value"`
	}
	if err := conn.Raw(`SELECT "value" FROM settings WHERE "key" = 'log_retention_days'`).Scan(&retentionRows).Error; err != nil {
		t.Fatalf("query log_retention_days failed: %v", err)
	}
	if len(retentionRows) != 1 || retentionRows[0].Value != "7" {
		t.Fatalf("log_retention_days unexpected: %#v", retentionRows)
	}
	for _, table := range []string{"relay_logs", "stats_models", "stats_channels"} {
		if conn.Migrator().HasTable(table) {
			t.Fatalf("expected legacy table %s to be dropped", table)
		}
	}
	var llmCount int64
	if err := conn.Table("llm_infos").Count(&llmCount).Error; err != nil {
		t.Fatalf("count llm_infos failed: %v", err)
	}
	if llmCount != 1 {
		t.Fatalf("llm_infos rows = %d, want 1 (pricing preserved)", llmCount)
	}

	// 所有注册迁移版本都应记录为成功。
	type recordRow struct {
		Version int // 版本号。
		Status  int // 状态。
	}
	records := make([]recordRow, 0)
	if err := conn.Table("migration_records").Find(&records).Error; err != nil {
		t.Fatalf("query migration_records failed: %v", err)
	}
	statusByVersion := map[int]int{}
	for _, record := range records {
		statusByVersion[record.Version] = record.Status
	}
	versions := []int{3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}
	for _, version := range versions {
		if statusByVersion[version] != 1 {
			t.Fatalf("migration version %d status = %d, want 1 (records=%v)", version, statusByVersion[version], records)
		}
	}
}

func hasColumnForTest(conn *gorm.DB, table, column string) bool {
	columnTypes, err := conn.Migrator().ColumnTypes(table)
	if err != nil {
		return false
	}
	for _, columnType := range columnTypes {
		if strings.EqualFold(columnType.Name(), column) {
			return true
		}
	}
	return false
}
