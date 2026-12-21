package migrate

import "testing"

func TestRequestLogFidelityColumnDefinitions(t *testing.T) {
	body, url := requestLogFidelityColumnDefinitions("mysql")
	if body != "LONGTEXT" || url != "VARCHAR(2048)" {
		t.Fatalf("mysql definitions = %q/%q, want LONGTEXT/VARCHAR(2048)", body, url)
	}
	for _, dialect := range []string{"sqlite", "postgres"} {
		body, url = requestLogFidelityColumnDefinitions(dialect)
		if body != "TEXT" || url != "TEXT" {
			t.Fatalf("%s definitions = %q/%q, want TEXT/TEXT", dialect, body, url)
		}
	}
}

func TestMigrateRequestLogFidelityLegacyTable(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE request_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			started_at DATETIME,
			status TEXT,
			model TEXT
		)`,
		`INSERT INTO request_logs (started_at, status, model) VALUES (CURRENT_TIMESTAMP, 'success', 'legacy-model')`,
	)

	for range 2 {
		if err := migrateRequestLogFidelity(db); err != nil {
			t.Fatalf("migrateRequestLogFidelity failed: %v", err)
		}
	}
	for _, column := range []string{
		"effective_request_body",
		"effective_request_headers",
		"effective_request_url",
		"upstream_response_body",
	} {
		requireColumn(t, db, "request_logs", column)
	}

	var row struct {
		EffectiveRequestBody    string `gorm:"column:effective_request_body"`    // 实际出站请求体。
		EffectiveRequestHeaders string `gorm:"column:effective_request_headers"` // 实际出站请求头。
		EffectiveRequestURL     string `gorm:"column:effective_request_url"`     // 实际出站请求地址。
		UpstreamResponseBody    string `gorm:"column:upstream_response_body"`    // 上游原始响应体。
	}
	if err := db.Table("request_logs").Where("model = ?", "legacy-model").Take(&row).Error; err != nil {
		t.Fatalf("read migrated legacy row failed: %v", err)
	}
	if row.EffectiveRequestBody != "" || row.EffectiveRequestHeaders != "" ||
		row.EffectiveRequestURL != "" || row.UpstreamResponseBody != "" {
		t.Fatalf("legacy row fidelity columns should normalize to empty: %+v", row)
	}
}

func TestMigrateRequestLogFidelityFreshSchemaAndMissingTable(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateRequestLogFidelity(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE request_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			effective_request_body TEXT,
			effective_request_headers TEXT,
			effective_request_url TEXT,
			upstream_response_body TEXT
		)`,
		`INSERT INTO request_logs (
			effective_request_body, effective_request_headers, effective_request_url, upstream_response_body
		) VALUES ('{"model":"m"}', 'Content-Type: application/json', 'https://upstream.example/v1/chat', '{"ok":true}')`,
	)
	for range 2 {
		if err := migrateRequestLogFidelity(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	var row struct {
		EffectiveRequestBody    string `gorm:"column:effective_request_body"`    // 实际出站请求体。
		EffectiveRequestHeaders string `gorm:"column:effective_request_headers"` // 实际出站请求头。
		EffectiveRequestURL     string `gorm:"column:effective_request_url"`     // 实际出站请求地址。
		UpstreamResponseBody    string `gorm:"column:upstream_response_body"`    // 上游原始响应体。
	}
	if err := db.Table("request_logs").Take(&row).Error; err != nil {
		t.Fatalf("read fresh row failed: %v", err)
	}
	if row.EffectiveRequestBody != `{"model":"m"}` ||
		row.EffectiveRequestHeaders != "Content-Type: application/json" ||
		row.EffectiveRequestURL != "https://upstream.example/v1/chat" ||
		row.UpstreamResponseBody != `{"ok":true}` {
		t.Fatalf("fresh schema migration changed existing values: %+v", row)
	}
}
