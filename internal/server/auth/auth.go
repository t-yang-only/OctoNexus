package auth

import (
	"crypto/rand"
	"encoding/base64"
	"math/big"
	"os"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/charmbracelet/log"
	"github.com/golang-jwt/jwt/v5"
)

const jwtSecretEnv = "OCTOPUS_AUTH_JWT_SECRET"

var (
	jwtSecretOnce sync.Once
	jwtSecretKey  []byte
	// jwtRandRead 独立成变量便于测试模拟随机源失败时的降级路径。
	jwtRandRead = rand.Read
)

// resetJWTSecretCache 仅用于测试模拟进程重启后重新加载密钥。
func resetJWTSecretCache() {
	jwtSecretOnce = sync.Once{}
	jwtSecretKey = nil
}

// getJWTSecret 获取 JWT 签名密钥: 环境变量优先, 其次读取设置表中的持久化密钥,
// 均为空时生成 32 字节随机密钥并写回设置表; 仅在随机源失败时退回旧的用户名密码方案。
func getJWTSecret() []byte {
	jwtSecretOnce.Do(func() {
		if envSecret := os.Getenv(jwtSecretEnv); envSecret != "" {
			jwtSecretKey = []byte(envSecret)
			return
		}
		if secret, err := op.SettingGetString(model.SettingKeyJWTSecret); err == nil && secret != "" {
			jwtSecretKey = []byte(secret)
			return
		}
		b := make([]byte, 32)
		if _, err := jwtRandRead(b); err != nil {
			user := op.UserGet()
			jwtSecretKey = []byte(user.Username + user.Password)
			log.Warnf("failed to generate random JWT secret, using legacy method: %v", err)
			return
		}
		generated := base64.RawURLEncoding.EncodeToString(b)
		if err := op.SettingSetString(model.SettingKeyJWTSecret, generated); err != nil {
			// 无法持久化时仍在本次进程内使用生成的密钥。
			log.Warnf("failed to persist JWT secret: %v", err)
		}
		jwtSecretKey = []byte(generated)
	})
	return jwtSecretKey
}

func GenerateJWTToken(expiresSec int) (string, int, error) {
	now := time.Now()
	maxAge := int((15 * time.Minute).Seconds())
	if expiresSec > 0 {
		maxAge = expiresSec
	} else if expiresSec == -1 {
		maxAge = int((30 * 24 * time.Hour).Seconds())
	}
	claims := &jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
		Issuer:    conf.APP_NAME,
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(maxAge) * time.Second)),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(getJWTSecret())
	if err != nil {
		return "", 0, err
	}
	return token, maxAge, nil
}

func VerifyJWTToken(token string) bool {
	jwtToken, err := jwt.Parse(token, func(token *jwt.Token) (interface{}, error) {
		return getJWTSecret(), nil
	})
	if err != nil || !jwtToken.Valid {
		return false
	}
	return true
}

func GenerateAPIKey() string {
	const keyChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, 48)
	maxI := big.NewInt(int64(len(keyChars)))
	for i := range b {
		n, err := rand.Int(rand.Reader, maxI)
		if err != nil {
			return ""
		}
		b[i] = keyChars[n.Int64()]
	}
	return "sk-" + conf.APP_NAME + "-" + string(b)
}
