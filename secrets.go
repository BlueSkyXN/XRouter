package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var secretIDPattern = regexp.MustCompile(`^sec_[a-f0-9]{32}$`)

type SecretMetadata struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}
type encryptedSecret struct {
	SecretMetadata
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}
type SecretStore struct {
	dir  string
	aead cipher.AEAD
}

func openSecretStore(cfg Config) (*SecretStore, error) {
	if cfg.Server.StateDir == "" {
		return nil, fmt.Errorf("secret store requires server.state_dir")
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv(cfg.Server.SecretKeyEnv))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("secret master key must be a base64-encoded 32-byte value in the configured environment variable")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SecretStore{filepath.Join(cfg.Server.StateDir, "secrets"), aead}, nil
}

func (ss *SecretStore) Create(value string) (SecretMetadata, error) {
	if strings.TrimSpace(value) == "" || len(value) > 16384 {
		return SecretMetadata{}, fmt.Errorf("secret must contain 1..16384 bytes")
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return SecretMetadata{}, err
	}
	m := SecretMetadata{fmt.Sprintf("sec_%x", idBytes), time.Now().UTC()}
	nonce := make([]byte, ss.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return SecretMetadata{}, err
	}
	v := encryptedSecret{m, nonce, ss.aead.Seal(nil, nonce, []byte(value), []byte(m.ID))}
	data, err := json.Marshal(v)
	if err != nil {
		return SecretMetadata{}, err
	}
	if err = os.MkdirAll(ss.dir, 0700); err != nil {
		return SecretMetadata{}, err
	}
	if err = writeAtomicFile(filepath.Join(ss.dir, m.ID+".json"), data); err != nil {
		return SecretMetadata{}, err
	}
	return m, nil
}

func (ss *SecretStore) read(id string) (encryptedSecret, error) {
	var v encryptedSecret
	if !secretIDPattern.MatchString(id) {
		return v, fmt.Errorf("invalid secret reference")
	}
	f, err := os.Open(filepath.Join(ss.dir, id+".json"))
	if err != nil {
		return v, fmt.Errorf("secret %s is unavailable", id)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &v) != nil || v.ID != id || len(v.Nonce) != ss.aead.NonceSize() || v.CreatedAt.IsZero() {
		return v, fmt.Errorf("invalid encrypted secret %s", id)
	}
	return v, nil
}

func (ss *SecretStore) Resolve(id string) (string, error) {
	v, err := ss.read(id)
	if err != nil {
		return "", err
	}
	b, err := ss.aead.Open(nil, v.Nonce, v.Ciphertext, []byte(id))
	if err != nil {
		return "", fmt.Errorf("secret %s authentication failed", id)
	}
	return string(b), nil
}

func (ss *SecretStore) List() ([]SecretMetadata, error) {
	entries, err := os.ReadDir(ss.dir)
	if os.IsNotExist(err) {
		return []SecretMetadata{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []SecretMetadata{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		v, err := ss.read(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		out = append(out, v.SecretMetadata)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (c *Config) resolveSecrets() error {
	c.secretValues = make(map[string]string)
	var ss *SecretStore
	for _, a := range c.Accounts {
		id := a.Credential.Secret
		if id == "" || (a.Enabled != nil && !*a.Enabled) {
			continue
		}
		var err error
		if ss == nil {
			ss, err = openSecretStore(*c)
			if err != nil {
				return err
			}
		}
		value, err := ss.Resolve(id)
		if err != nil {
			return err
		}
		c.secretValues[id] = value
	}
	return nil
}
