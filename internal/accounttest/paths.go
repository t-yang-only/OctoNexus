package accounttest

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/bestruirui/octopus/internal/conf"
)

// DataDir returns the directory that holds the application database and auxiliary caches.
func DataDir() string {
	if value := strings.TrimSpace(os.Getenv("OCTONEXUS_DATA_DIR")); value != "" {
		return value
	}
	dbPath := strings.TrimSpace(conf.AppConfig.Database.Path)
	if dbPath == "" || dbPath == ":memory:" {
		return "data"
	}
	dir := filepath.Dir(dbPath)
	if dir == "." {
		return "."
	}
	return dir
}

// FingerprintCachePath returns the shared Go/Rust Dubias cache file path.
func FingerprintCachePath() string {
	if value := strings.TrimSpace(os.Getenv("OCTONEXUS_DUBIAS_DIR")); value != "" {
		if strings.HasSuffix(strings.ToLower(value), ".bin") {
			return value
		}
		return filepath.Join(value, "data.bin")
	}
	return filepath.Join(DataDir(), "cache", "dubias", "data.bin")
}

// HistoryPath returns the fingerprint history JSON path.
func HistoryPath() string {
	if value := strings.TrimSpace(os.Getenv("OCTONEXUS_ACCOUNT_TEST_HISTORY")); value != "" {
		return value
	}
	return filepath.Join(DataDir(), "account_test_history.json")
}
