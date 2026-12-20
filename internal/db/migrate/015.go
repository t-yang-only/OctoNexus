package migrate

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
)

const (
	siteDefaultGroupKey  = "default"     // site_models 未分组时的默认分组键。
	siteModelsTableName  = "site_models" // 站点模型表名。
	siteModelRouteChat   = "openai_chat" // 默认路由类型。
	siteScopedModelIndex = "idx_site_account_group_model"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 15,
		Up:      migrateSiteModelsAndGroupCompatibility,
	})
}

// migrateSiteModelsAndGroupCompatibility 合并 Hureru 003+004+005 与官方 #105 所需结构修复:
//   - site_models 补齐分组与路由字段，旧数据按模型名推断路由类型；
//   - 迁移并删除旧 site_disabled_models 表；
//   - 将 (site_account_id, model_name) 旧唯一索引替换为按分组隔离的新唯一索引；
//   - 补回被官方 006 删除的 groups.match_regex，以及被官方 008 删除的 channels.auto_group。
//
// 所有步骤都先判断表与列是否存在，兼容全新库、局部升级与重复执行。
func migrateSiteModelsAndGroupCompatibility(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if err := migrateSiteModelsToGroupScoped(db); err != nil {
		return err
	}
	if err := migrateLegacySiteDisabledModels(db); err != nil {
		return err
	}
	if _, err := ensurePhysicalColumn(
		db, "groups", "match_regex",
		nullableTextColumnDefinition(db, 1024, ""),
	); err != nil {
		return err
	}
	if _, err := ensurePhysicalColumn(
		db, "channels", "auto_group",
		"INTEGER NOT NULL DEFAULT 0",
	); err != nil {
		return err
	}
	return nil
}

// migrateSiteModelsToGroupScoped 为 site_models 补齐分组、路由与停用字段并回填旧行。
func migrateSiteModelsToGroupScoped(db *gorm.DB) error {
	if !db.Migrator().HasTable(siteModelsTableName) {
		return nil
	}

	columns := []struct {
		name       string // 列名。
		definition string // 列定义。
	}{
		{"group_key", textColumnDefinition(db, 128, siteDefaultGroupKey)},
		{"route_type", "VARCHAR(32) NOT NULL DEFAULT '" + siteModelRouteChat + "'"},
		{"route_source", "VARCHAR(32) NOT NULL DEFAULT 'sync_inferred'"},
		{"manual_override", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"route_raw_payload", textColumnDefinition(db, 4096, "")},
		{"route_updated_at", timestampColumnDefinition(db)},
		{"disabled", "BOOLEAN NOT NULL DEFAULT FALSE"},
	}
	added := make(map[string]bool, len(columns))
	for _, column := range columns {
		wasAdded, err := ensurePhysicalColumn(db, siteModelsTableName, column.name, column.definition)
		if err != nil {
			return err
		}
		added[column.name] = wasAdded
	}

	if hasPhysicalColumn(db, siteModelsTableName, "group_key") {
		if err := db.Exec(
			"UPDATE "+quoteIdent(db, siteModelsTableName)+" SET "+quoteIdent(db, "group_key")+" = ? WHERE group_key IS NULL OR TRIM(group_key) = ''",
			siteDefaultGroupKey,
		).Error; err != nil {
			return fmt.Errorf("failed to backfill site_models.group_key: %w", err)
		}
	}

	// 兼容旧列或局部升级可能留下的空值，不改变已有有效取值。
	normalizations := []string{
		"UPDATE site_models SET manual_override = FALSE WHERE manual_override IS NULL",
		"UPDATE site_models SET route_source = 'sync_inferred' WHERE route_source IS NULL OR TRIM(route_source) = ''",
		"UPDATE site_models SET route_raw_payload = '' WHERE route_raw_payload IS NULL",
		"UPDATE site_models SET disabled = FALSE WHERE disabled IS NULL",
	}
	for _, statement := range normalizations {
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("failed to normalize site_models columns: %w", err)
		}
	}

	required := []string{
		"id", "model_name", "route_type", "route_source",
		"manual_override", "route_updated_at",
	}
	canBackfill := true
	for _, column := range required {
		if !hasPhysicalColumn(db, siteModelsTableName, column) {
			canBackfill = false
			break
		}
	}
	if canBackfill {
		type siteModelRow struct {
			ID                int    // 站点模型主键。
			ModelName         string // 模型名称。
			RouteType         string // 当前路由类型。
			RouteSource       string // 当前路由来源。
			ManualOverride    bool   // 是否人工覆盖。
			HasRouteUpdatedAt int    `gorm:"column:has_route_updated_at"` // 是否已有路由更新时间标记。
		}
		rows := make([]siteModelRow, 0)
		if err := db.Table(siteModelsTableName).
			Select("id, model_name, route_type, route_source, manual_override, CASE WHEN route_updated_at IS NULL THEN 0 ELSE 1 END AS has_route_updated_at").
			Order("id ASC").
			Find(&rows).Error; err != nil {
			return fmt.Errorf("failed to read site_models for route backfill: %w", err)
		}
		for _, row := range rows {
			routeType := strings.TrimSpace(row.RouteType)
			routeSource := strings.TrimSpace(row.RouteSource)
			// 保留人工覆盖与运行时学习得到的路由，迁移只推断同步得到的旧数据。
			if row.ManualOverride || routeSource == "manual_override" || routeSource == "runtime_learned" {
				continue
			}
			inferred := inferLegacySiteModelRouteType(row.ModelName)
			needInfer := added["route_type"] ||
				routeType == "" ||
				routeSource == "" ||
				(routeSource == "sync_inferred" && routeType == siteModelRouteChat && inferred != siteModelRouteChat && row.HasRouteUpdatedAt == 0)
			if !needInfer {
				continue
			}
			if err := db.Exec(
				`UPDATE site_models SET
					route_type = ?,
					route_source = CASE WHEN TRIM(COALESCE(route_source, '')) = '' THEN 'sync_inferred' ELSE route_source END,
					manual_override = COALESCE(manual_override, FALSE),
					disabled = COALESCE(disabled, FALSE),
					route_updated_at = COALESCE(route_updated_at, CURRENT_TIMESTAMP)
				WHERE id = ?`,
				inferred, row.ID,
			).Error; err != nil {
				return fmt.Errorf("failed to backfill site_models row %d: %w", row.ID, err)
			}
		}
	}

	return replaceSiteModelUniqueIndex(db)
}

// replaceSiteModelUniqueIndex 删除旧 (site_account_id, model_name) 唯一索引并确保分组作用域唯一索引存在。
func replaceSiteModelUniqueIndex(db *gorm.DB) error {
	if !db.Migrator().HasTable(siteModelsTableName) {
		return nil
	}
	switch db.Dialector.Name() {
	case "sqlite":
		type sqliteIndexRow struct {
			Name   string `gorm:"column:name"`   // 索引名。
			Unique int    `gorm:"column:unique"` // 是否唯一索引。
		}
		indexes := make([]sqliteIndexRow, 0)
		if err := db.Raw("PRAGMA index_list('site_models')").Scan(&indexes).Error; err != nil {
			return fmt.Errorf("failed to inspect site_models indexes: %w", err)
		}
		for _, index := range indexes {
			name := strings.TrimSpace(index.Name)
			if index.Unique == 0 || name == "" || name == siteScopedModelIndex {
				continue
			}
			columns, err := sqliteIndexColumns(db, name)
			if err != nil {
				return err
			}
			if len(columns) == 2 &&
				strings.EqualFold(columns[0], "site_account_id") &&
				strings.EqualFold(columns[1], "model_name") {
				if err := db.Exec("DROP INDEX IF EXISTS " + quoteIdent(db, name)).Error; err != nil {
					return fmt.Errorf("failed to drop legacy site_models index %s: %w", name, err)
				}
			}
		}
	default:
		for _, name := range []string{
			"idx_site_account_model",
			"idx_site_models_site_account_id_model_name",
		} {
			if err := dropIndexIfExists(db, siteModelsTableName, name); err != nil {
				return err
			}
		}
	}

	if err := ensureIndex(
		db, siteModelsTableName, siteScopedModelIndex, true,
		"site_account_id", "group_key", "model_name",
	); err != nil {
		return err
	}
	return nil
}

// sqliteIndexColumns 读取 SQLite 索引的列名顺序。
func sqliteIndexColumns(db *gorm.DB, indexName string) ([]string, error) {
	type sqliteIndexColumn struct {
		Name string `gorm:"column:name"` // 列名。
	}
	columns := make([]sqliteIndexColumn, 0)
	escaped := strings.ReplaceAll(indexName, "'", "''")
	if err := db.Raw(fmt.Sprintf("PRAGMA index_info('%s')", escaped)).Scan(&columns).Error; err != nil {
		return nil, fmt.Errorf("failed to inspect site_models index %s: %w", indexName, err)
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, column.Name)
	}
	return names, nil
}

// migrateLegacySiteDisabledModels 把旧 site_disabled_models 中的站点级禁用模型回填到 site_models.disabled。
func migrateLegacySiteDisabledModels(db *gorm.DB) error {
	if !db.Migrator().HasTable("site_disabled_models") {
		return nil
	}
	canBackfill := db.Migrator().HasTable(siteModelsTableName) &&
		db.Migrator().HasTable("site_accounts") &&
		hasPhysicalColumn(db, "site_disabled_models", "site_id") &&
		hasPhysicalColumn(db, "site_disabled_models", "model_name") &&
		hasPhysicalColumn(db, siteModelsTableName, "site_account_id") &&
		hasPhysicalColumn(db, siteModelsTableName, "model_name") &&
		hasPhysicalColumn(db, siteModelsTableName, "disabled") &&
		hasPhysicalColumn(db, "site_accounts", "id") &&
		hasPhysicalColumn(db, "site_accounts", "site_id")
	if canBackfill {
		type legacyDisabledModel struct {
			SiteID    int    // 所属站点主键。
			ModelName string // 被禁用的模型名称。
		}
		rows := make([]legacyDisabledModel, 0)
		if err := db.Table("site_disabled_models").
			Select("site_id, model_name").
			Find(&rows).Error; err != nil {
			return fmt.Errorf("failed to query legacy site_disabled_models: %w", err)
		}
		seen := make(map[string]struct{}, len(rows))
		for _, row := range rows {
			modelName := strings.TrimSpace(row.ModelName)
			if row.SiteID == 0 || modelName == "" {
				continue
			}
			key := fmt.Sprintf("%d\x00%s", row.SiteID, modelName)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if err := db.Exec(
				"UPDATE site_models SET disabled = ? WHERE model_name = ? AND site_account_id IN (SELECT id FROM site_accounts WHERE site_id = ?)",
				true, modelName, row.SiteID,
			).Error; err != nil {
				return fmt.Errorf("failed to backfill legacy disabled model %q for site %d: %w", modelName, row.SiteID, err)
			}
		}
	}
	if err := db.Migrator().DropTable("site_disabled_models"); err != nil {
		return fmt.Errorf("failed to drop site_disabled_models: %w", err)
	}
	return nil
}
