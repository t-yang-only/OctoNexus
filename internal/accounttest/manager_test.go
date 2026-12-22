package accounttest

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStatusMissingCache(t *testing.T) {
	t.Setenv("OCTONEXUS_DUBIAS_DIR", t.TempDir())
	manager := &Manager{}
	status := manager.Status()
	if status.Ready || !status.Stale || status.SourceURL == "" {
		t.Fatalf("unexpected missing-cache status: %+v", status)
	}
	if status.Error != "" {
		t.Fatalf("status should not trigger network: %+v", status)
	}
}

func TestManagerRefreshFromNetwork(t *testing.T) {
	if os.Getenv("OCTONEXUS_TEST_DUBIAS_NETWORK") == "" {
		t.Skip("set OCTONEXUS_TEST_DUBIAS_NETWORK=1 to exercise the published Dubias data source")
	}
	dir := t.TempDir()
	t.Setenv("OCTONEXUS_DUBIAS_DIR", dir)
	manager := &Manager{}
	status := manager.Refresh(context.Background())
	if !status.Ready || status.Error != "" {
		t.Fatalf("refresh failed: %+v", status)
	}
	if status.ModelCount < 2 || status.SampleCount <= 0 || status.BuiltAt == "" || status.DetectorSHA256 == "" {
		t.Fatalf("incomplete status: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "data.bin")); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}
	// A second refresh against the same detector must succeed without redownloading the payload.
	again := manager.Refresh(context.Background())
	if !again.Ready || again.Error != "" || again.DetectorSHA256 != status.DetectorSHA256 {
		t.Fatalf("second refresh failed: %+v", again)
	}
}
