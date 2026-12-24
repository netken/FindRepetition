package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	passwordIterations = 210000
	sessionLifetime    = 24 * time.Hour
)

type passwordRecord struct {
	Algorithm  string `json:"algorithm"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
}

type authManager struct {
	mu       sync.RWMutex
	dataDir  string
	filePath string
	record   *passwordRecord
	sessions map[string]time.Time
	attempts map[string]loginAttempt
}

type loginAttempt struct {
	Failures int
	Window   time.Time
}

func newAuthManager(dataDir string) (*authManager, error) {
	manager := &authManager{
		dataDir:  dataDir,
		filePath: filepath.Join(dataDir, "auth.json"),
		sessions: make(map[string]time.Time),
		attempts: make(map[string]loginAttempt),
	}
	data, err := os.ReadFile(manager.filePath)
	if errors.Is(err, fs.ErrNotExist) {
		return manager, nil
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取登录配置：%s", readableError(err))
	}
	var record passwordRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, errors.New("登录配置文件已损坏")
	}
	if record.Algorithm != "pbkdf2-sha256" || record.Iterations < 10000 || record.Salt == "" || record.Hash == "" {
		return nil, errors.New("登录配置格式无效")
	}
	manager.record = &record
	return manager, nil
}

func (manager *authManager) SetupRequired() bool {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.record == nil
}

func (manager *authManager) SetInitialPassword(password string) error {
	if len(password) < 8 {
		return errors.New("密码至少需要 8 个字符")
	}
	if len(password) > 256 {
		return errors.New("密码过长")
	}

	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.record != nil {
		return errors.New("管理员密码已经设置")
	}

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return errors.New("无法生成密码盐值")
	}
	derived := derivePasswordKey([]byte(password), salt, passwordIterations, 32)
	record := passwordRecord{
		Algorithm:  "pbkdf2-sha256",
		Iterations: passwordIterations,
		Salt:       base64.RawStdEncoding.EncodeToString(salt),
		Hash:       base64.RawStdEncoding.EncodeToString(derived),
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	temporary := manager.filePath + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return fmt.Errorf("无法保存登录配置：%s", readableError(err))
	}
	if err := os.Rename(temporary, manager.filePath); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("无法保存登录配置：%s", readableError(err))
	}
	manager.record = &record
	return nil
}

func (manager *authManager) VerifyPassword(password string) bool {
	manager.mu.RLock()
	record := manager.record
	manager.mu.RUnlock()
	if record == nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(record.Salt)
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(record.Hash)
	if err != nil {
		return false
	}
	actual := derivePasswordKey([]byte(password), salt, record.Iterations, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func (manager *authManager) LoginAllowed(client string, now time.Time) bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	attempt, exists := manager.attempts[client]
	if !exists || now.Sub(attempt.Window) > time.Minute {
		return true
	}
	return attempt.Failures < 8
}

func (manager *authManager) RecordLogin(client string, success bool, now time.Time) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if success {
		delete(manager.attempts, client)
		return
	}
	attempt := manager.attempts[client]
	if attempt.Window.IsZero() || now.Sub(attempt.Window) > time.Minute {
		attempt = loginAttempt{Window: now}
	}
	attempt.Failures++
	manager.attempts[client] = attempt
}

func (manager *authManager) CreateSession(now time.Time) (string, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	manager.mu.Lock()
	defer manager.mu.Unlock()
	for existing, expiry := range manager.sessions {
		if !expiry.After(now) {
			delete(manager.sessions, existing)
		}
	}
	manager.sessions[token] = now.Add(sessionLifetime)
	return token, nil
}

func (manager *authManager) ValidSession(token string, now time.Time) bool {
	if token == "" {
		return false
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	expiry, exists := manager.sessions[token]
	if !exists {
		return false
	}
	if !expiry.After(now) {
		delete(manager.sessions, token)
		return false
	}
	return true
}

func (manager *authManager) DeleteSession(token string) {
	if token == "" {
		return
	}
	manager.mu.Lock()
	delete(manager.sessions, token)
	manager.mu.Unlock()
}

// derivePasswordKey 实现 PBKDF2-HMAC-SHA256，避免为单一用途引入第三方依赖。
func derivePasswordKey(password, salt []byte, iterations, keyLength int) []byte {
	hashLength := sha256.Size
	blocks := (keyLength + hashLength - 1) / hashLength
	derived := make([]byte, 0, blocks*hashLength)
	for block := 1; block <= blocks; block++ {
		counter := make([]byte, 4)
		binary.BigEndian.PutUint32(counter, uint32(block))
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		_, _ = mac.Write(counter)
		current := mac.Sum(nil)
		accumulator := append([]byte(nil), current...)
		for round := 1; round < iterations; round++ {
			mac = hmac.New(sha256.New, password)
			_, _ = mac.Write(current)
			current = mac.Sum(nil)
			for index := range accumulator {
				accumulator[index] ^= current[index]
			}
		}
		derived = append(derived, accumulator...)
	}
	return derived[:keyLength]
}

func randomToken() string {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value)
}
