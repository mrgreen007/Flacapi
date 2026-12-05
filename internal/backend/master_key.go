package backend

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnsureMasterKey returns a 32-byte base64 master key for extension storage encryption.
// It checks FLACAPI_MASTER_KEY first, then persists or generates dataDir/.master_key.
func EnsureMasterKey(dataDir string) (string, error) {
	if envKey := strings.TrimSpace(os.Getenv("FLACAPI_MASTER_KEY")); envKey != "" {
		decoded, err := base64.StdEncoding.DecodeString(envKey)
		if err != nil || len(decoded) != 32 {
			return "", fmt.Errorf("FLACAPI_MASTER_KEY must be 32 base64-encoded bytes")
		}
		return envKey, nil
	}

	keyPath := filepath.Join(dataDir, ".master_key")
	if raw, err := os.ReadFile(keyPath); err == nil {
		keyStr := strings.TrimSpace(string(raw))
		if decoded, decErr := base64.StdEncoding.DecodeString(keyStr); decErr == nil && len(decoded) == 32 {
			return keyStr, nil
		}
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate master key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf)
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return "", fmt.Errorf("create data directory for master key: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(encoded+"\n"), 0600); err != nil {
		return "", fmt.Errorf("persist master key: %w", err)
	}
	return encoded, nil
}
