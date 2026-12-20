package auth

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/golang-jwt/jwt/v5"
)

// initAuthTestDB 为每个测试创建独立 SQLite 数据库并初始化设置与用户缓存。
func initAuthTestDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.db")
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		resetJWTSecretCache()
	})
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	if err := op.UserInit(); err != nil {
		t.Fatalf("init user: %v", err)
	}
	resetJWTSecretCache()
}

func readStoredJWTSecret(t *testing.T) string {
	t.Helper()
	var setting model.Setting
	if err := db.GetDB().Where("key = ?", model.SettingKeyJWTSecret).First(&setting).Error; err != nil {
		t.Fatalf("read jwt_secret setting: %v", err)
	}
	return setting.Value
}

func TestJWTSecretPersistsAcrossCacheReset(t *testing.T) {
	t.Setenv(jwtSecretEnv, "")
	initAuthTestDB(t)

	token1, maxAge, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if maxAge != 60 {
		t.Fatalf("maxAge = %d, want 60", maxAge)
	}
	if !VerifyJWTToken(token1) {
		t.Fatalf("token should verify")
	}

	stored := readStoredJWTSecret(t)
	if stored == "" {
		t.Fatalf("jwt_secret was not persisted")
	}
	raw, err := base64.RawURLEncoding.DecodeString(stored)
	if err != nil || len(raw) != 32 {
		t.Fatalf("persisted secret should be base64 RawURL of 32 bytes, got %q (err=%v)", stored, err)
	}
	if cached, err := op.SettingGetString(model.SettingKeyJWTSecret); err != nil || cached != stored {
		t.Fatalf("setting cache secret = %q (err=%v), want %q", cached, err, stored)
	}

	// 模拟进程重启: 清空内存密钥并重新从数据库加载设置缓存。
	resetJWTSecretCache()
	if err := op.InitCache(); err != nil {
		t.Fatalf("re-init cache: %v", err)
	}
	token2, _, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate second token: %v", err)
	}
	if readStoredJWTSecret(t) != stored {
		t.Fatalf("persisted secret changed after reload")
	}
	if !VerifyJWTToken(token1) || !VerifyJWTToken(token2) {
		t.Fatalf("tokens should verify after cache reset/reload")
	}

	// 修改持久化密钥后, 重新加载缓存需让旧 token 失效。
	if err := op.SettingSetString(model.SettingKeyJWTSecret, "rotated-secret-value"); err != nil {
		t.Fatalf("rotate secret: %v", err)
	}
	resetJWTSecretCache()
	if VerifyJWTToken(token1) {
		t.Fatalf("old token should not verify after secret rotation")
	}
	token3, _, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate rotated token: %v", err)
	}
	if !VerifyJWTToken(token3) {
		t.Fatalf("rotated token should verify")
	}
}

func TestJWTSecretEnvOverride(t *testing.T) {
	t.Setenv(jwtSecretEnv, "env-secret-for-test")
	initAuthTestDB(t)

	token, _, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	parsed, err := jwt.Parse(token, func(_ *jwt.Token) (interface{}, error) {
		return []byte("env-secret-for-test"), nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("token should be signed with env secret: %v", err)
	}
	if !VerifyJWTToken(token) {
		t.Fatalf("token should verify with env override")
	}
	if stored := readStoredJWTSecret(t); stored != "" {
		t.Fatalf("env override should not persist secret, got %q", stored)
	}

	// 切换环境变量后需重新加载缓存才生效。
	t.Setenv(jwtSecretEnv, "another-env-secret")
	resetJWTSecretCache()
	if VerifyJWTToken(token) {
		t.Fatalf("old token should not verify after env secret change")
	}
	token2, _, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate second token: %v", err)
	}
	parsed, err = jwt.Parse(token2, func(_ *jwt.Token) (interface{}, error) {
		return []byte("another-env-secret"), nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("second token should use new env secret: %v", err)
	}
}

func TestJWTSecretFallbackWhenRandomFails(t *testing.T) {
	t.Setenv(jwtSecretEnv, "")
	initAuthTestDB(t)

	oldRandRead := jwtRandRead
	jwtRandRead = func([]byte) (int, error) { return 0, errors.New("random source unavailable") }
	t.Cleanup(func() { jwtRandRead = oldRandRead })
	resetJWTSecretCache()

	token, _, err := GenerateJWTToken(60)
	if err != nil {
		t.Fatalf("generate token with fallback secret: %v", err)
	}
	user := op.UserGet()
	fallback := user.Username + user.Password
	parsed, err := jwt.Parse(token, func(_ *jwt.Token) (interface{}, error) {
		return []byte(fallback), nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("token should be signed with legacy username+password secret: %v", err)
	}
	if stored := readStoredJWTSecret(t); stored != "" {
		t.Fatalf("fallback should not persist a generated secret, got %q", stored)
	}
	if !VerifyJWTToken(token) {
		t.Fatalf("fallback token should verify")
	}

	// 确保重置测试相关状态后设置缓存仍可正常读取。
	if _, err := op.SettingGetString(model.SettingKeyJWTSecret); err != nil {
		t.Fatalf("setting cache unavailable: %v", err)
	}
}
