package migrate

import "testing"

func TestMigrateSiteModelHourlyStatsPartialLegacyUpgrade(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE stats_site_model_hourlies (
			hour INTEGER NOT NULL,
			site_account_id INTEGER NOT NULL,
			group_key TEXT NOT NULL,
			model_name TEXT NOT NULL,
			date TEXT NOT NULL,
			PRIMARY KEY (hour, site_account_id, group_key, model_name)
		)`,
		`INSERT INTO stats_site_model_hourlies (hour, site_account_id, group_key, model_name, date)
		 VALUES (100, 1, 'default', 'gpt-4o', '20260101')`,
	)
	for range 2 {
		if err := migrateSiteModelHourlyStats(db); err != nil {
			t.Fatalf("migrateSiteModelHourlyStats failed: %v", err)
		}
	}
	requireColumn(t, db, "stats_site_model_hourlies", "last_request_at")
	requireSQLiteIndexColumns(t, db, "stats_site_model_hourlies", "idx_stats_site_model_account_hour",
		[]string{"site_account_id", "hour"})

	type hourlyRow struct {
		LastRequestAt int64 `gorm:"column:last_request_at"`
	}
	var row hourlyRow
	if err := db.Table("stats_site_model_hourlies").Select("last_request_at").Where("hour = 100").Take(&row).Error; err != nil {
		t.Fatalf("query stats_site_model_hourlies failed: %v", err)
	}
	if row.LastRequestAt != 0 {
		t.Fatalf("legacy last_request_at = %d, want 0", row.LastRequestAt)
	}
}

func TestMigrateSiteModelHourlyStatsFreshSchemaAndMissingTables(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateSiteModelHourlyStats(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE stats_site_model_hourlies (
			hour INTEGER NOT NULL,
			site_account_id INTEGER NOT NULL,
			group_key TEXT NOT NULL,
			model_name TEXT NOT NULL,
			date TEXT NOT NULL,
			last_request_at BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (hour, site_account_id, group_key, model_name)
		)`,
		`CREATE INDEX idx_stats_site_model_account_hour ON stats_site_model_hourlies(site_account_id, hour)`,
		`INSERT INTO stats_site_model_hourlies (hour, site_account_id, group_key, model_name, date, last_request_at)
		 VALUES (100, 1, 'default', 'gpt-4o', '20260101', 9876543210)`,
	)
	for range 2 {
		if err := migrateSiteModelHourlyStats(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	type hourlyRow struct {
		LastRequestAt int64 `gorm:"column:last_request_at"`
	}
	var row hourlyRow
	if err := db.Table("stats_site_model_hourlies").Select("last_request_at").Where("hour = 100").Take(&row).Error; err != nil {
		t.Fatalf("query stats_site_model_hourlies failed: %v", err)
	}
	if row.LastRequestAt != 9876543210 {
		t.Fatalf("fresh last_request_at = %d, want 9876543210", row.LastRequestAt)
	}
	requireSQLiteIndexColumns(t, db, "stats_site_model_hourlies", "idx_stats_site_model_account_hour",
		[]string{"site_account_id", "hour"})
}
