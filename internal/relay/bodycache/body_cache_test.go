package bodycache

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func patternBytes(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*31 + 7) % 251)
	}
	return data
}

func TestBodyCacheDefaultsAndEnv(t *testing.T) {
	t.Setenv(envBodyMaxMB, "")
	t.Setenv(envMemoryThresholdMB, "")
	t.Setenv(envTmpDir, "")
	t.Setenv(envTmpCleanupHours, "")
	if got := BodyMaxBytesFromEnv(); got != DefaultBodyMaxMB*bytesPerMB {
		t.Fatalf("default max=%d", got)
	}
	if got := MemoryThresholdBytesFromEnv(); got != DefaultMemoryThresholdMB*bytesPerMB {
		t.Fatalf("default threshold=%d", got)
	}
	if got := TmpDirFromEnv(); got != DefaultTmpDir {
		t.Fatalf("default tmp dir=%q", got)
	}
	if got := TmpCleanupOlderThanFromEnv(); got != DefaultTmpCleanupHours*time.Hour {
		t.Fatalf("default cleanup=%v", got)
	}

	t.Setenv(envBodyMaxMB, "12")
	t.Setenv(envMemoryThresholdMB, "3")
	t.Setenv(envTmpDir, t.TempDir())
	t.Setenv(envTmpCleanupHours, "5")
	if got := BodyMaxBytesFromEnv(); got != 12*bytesPerMB {
		t.Fatalf("env max=%d", got)
	}
	if got := MemoryThresholdBytesFromEnv(); got != 3*bytesPerMB {
		t.Fatalf("env threshold=%d", got)
	}
	if got := TmpCleanupOlderThanFromEnv(); got != 5*time.Hour {
		t.Fatalf("env cleanup=%v", got)
	}

	// 非法环境变量回退默认值。
	t.Setenv(envBodyMaxMB, "bad")
	t.Setenv(envMemoryThresholdMB, "-1")
	if got := BodyMaxBytesFromEnv(); got != DefaultBodyMaxMB*bytesPerMB {
		t.Fatalf("bad max fallback=%d", got)
	}
	if got := MemoryThresholdBytesFromEnv(); got != DefaultMemoryThresholdMB*bytesPerMB {
		t.Fatalf("bad threshold fallback=%d", got)
	}
}

func TestBodyCacheMemoryReplay(t *testing.T) {
	t.Setenv(envBodyMaxMB, "4")
	t.Setenv(envMemoryThresholdMB, "1")
	t.Setenv(envTmpDir, t.TempDir())

	data := patternBytes(64 * 1024)
	cache, err := New(io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer cache.Close()
	if cache.IsFile() {
		t.Fatalf("small body should stay in memory")
	}
	if cache.Size() != int64(len(data)) {
		t.Fatalf("size=%d want=%d", cache.Size(), len(data))
	}
	if cache.TmpPath() != "" {
		t.Fatalf("memory cache tmp path=%q", cache.TmpPath())
	}
	for attempt := 0; attempt < 3; attempt++ {
		reader, err := cache.NewReader()
		if err != nil {
			t.Fatalf("NewReader: %v", err)
		}
		got, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatalf("read attempt %d: %v", attempt, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("attempt %d content mismatch", attempt)
		}
	}
}

func TestBodyCacheSpillsToDiskAndReplays(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv(envBodyMaxMB, "4")
	t.Setenv(envMemoryThresholdMB, "1")
	t.Setenv(envTmpDir, tmpDir)

	data := patternBytes(2*1024*1024 + 123)
	cache, err := New(io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !cache.IsFile() {
		t.Fatalf("body over threshold should spill to disk")
	}
	tmpPath := cache.TmpPath()
	if tmpPath == "" {
		t.Fatalf("spilled cache has empty tmp path")
	}
	if _, err := os.Stat(tmpPath); err != nil {
		t.Fatalf("spill file missing: %v", err)
	}
	if !bytes.HasPrefix([]byte(filepath.Base(tmpPath)), []byte(TmpFilePrefix)) {
		t.Fatalf("spill file %q has unexpected prefix", tmpPath)
	}
	if cache.Size() != int64(len(data)) {
		t.Fatalf("size=%d want=%d", cache.Size(), len(data))
	}

	for attempt := 0; attempt < 3; attempt++ {
		reader, err := cache.NewReader()
		if err != nil {
			t.Fatalf("NewReader attempt %d: %v", attempt, err)
		}
		got, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatalf("read attempt %d: %v", attempt, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("attempt %d content mismatch (len=%d)", attempt, len(got))
		}
	}

	if err := cache.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("spill file still exists after Close: %v", err)
	}
	// 重复 Close 必须幂等。
	if err := cache.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := cache.NewReader(); err == nil {
		t.Fatalf("NewReader after Close should fail")
	}
}

func TestBodyCacheTooLarge(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv(envBodyMaxMB, "1")
	t.Setenv(envMemoryThresholdMB, "1")
	t.Setenv(envTmpDir, tmpDir)

	data := patternBytes(1024*1024 + 1)
	_, err := New(io.NopCloser(bytes.NewReader(data)))
	var tooLarge *BodyTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("want BodyTooLargeError, got %v", err)
	}
	if tooLarge.MaxBytes != 1024*1024 || tooLarge.ActualBytes != int64(len(data)) {
		t.Fatalf("unexpected error payload: %+v", tooLarge)
	}
	entries, readErr := os.ReadDir(tmpDir)
	if readErr != nil {
		t.Fatalf("read temp dir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("overflow body left temp files: %v", entries)
	}
}

func TestBodyCacheSpillDropsFileOnReadError(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv(envBodyMaxMB, "4")
	t.Setenv(envMemoryThresholdMB, "1")
	t.Setenv(envTmpDir, tmpDir)

	failing := io.NopCloser(io.MultiReader(
		bytes.NewReader(patternBytes(1024*1024+10)),
		errReader{err: errors.New("boom")},
	))
	if _, err := New(failing); err == nil {
		t.Fatalf("expected read error")
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed read left temp files: %v", entries)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestBodyCacheCleanupOldTmpFiles(t *testing.T) {
	dir := t.TempDir()
	oldFile := filepath.Join(dir, TmpFilePrefix+"old")
	newFile := filepath.Join(dir, TmpFilePrefix+"new")
	otherFile := filepath.Join(dir, "other-file")
	for _, path := range []string{oldFile, newFile, otherFile} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldFile, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes old: %v", err)
	}
	if err := os.Chtimes(otherFile, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes other: %v", err)
	}

	if err := CleanupOldTmpFiles(dir, TmpFilePrefix, 24*time.Hour); err != nil {
		t.Fatalf("CleanupOldTmpFiles: %v", err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("old temp file was not removed: %v", err)
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("new temp file should remain: %v", err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Fatalf("unrelated file should remain: %v", err)
	}

	// 不存在的目录不视为错误; 非法参数报错。
	if err := CleanupOldTmpFiles(filepath.Join(dir, "missing"), TmpFilePrefix, time.Hour); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
	if err := CleanupOldTmpFiles("", TmpFilePrefix, time.Hour); err == nil {
		t.Fatalf("empty dir should error")
	}
	if err := CleanupOldTmpFiles(dir, TmpFilePrefix, 0); err == nil {
		t.Fatalf("zero olderThan should error")
	}
}

func TestBodyCacheNilReader(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatalf("New(nil) should error")
	}
}
