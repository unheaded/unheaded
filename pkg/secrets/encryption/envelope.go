// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package encryption

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"unheaded/pkg/logger"
)

// EnvelopeEncryptor implements envelope encryption.
// In envelope encryption, data is encrypted with a Data Encryption Key (DEK),
// and the DEK is encrypted with a Key Encryption Key (KEK).
type EnvelopeEncryptor struct {
	kekProvider KEKProvider
	cache       *dekCache
	log         *logger.Logger
	// (mu sync.RWMutex previously here — DEK cache holds its own mutex,
	// kekProvider implementations are responsible for their own locking,
	// so EnvelopeEncryptor itself has no shared mutable state.)
}

// KEKProvider provides Key Encryption Keys.
type KEKProvider interface {
	// GetKEK retrieves a KEK by ID.
	GetKEK(ctx context.Context, keyID string) ([]byte, error)

	// CurrentKEKID returns the ID of the current KEK for encryption.
	CurrentKEKID() string

	// RotateKEK creates a new KEK and returns its ID.
	RotateKEK(ctx context.Context) (string, error)
}

// EnvelopeConfig configures the envelope encryptor.
type EnvelopeConfig struct {
	// KEKProvider provides key encryption keys.
	KEKProvider KEKProvider

	// DEKCacheSize is the maximum number of DEKs to cache.
	DEKCacheSize int

	// DEKCacheTTL is how long to cache DEKs.
	DEKCacheTTL time.Duration

	// Logger is the logger to use.
	Logger *logger.Logger
}

// NewEnvelopeEncryptor creates a new envelope encryptor.
func NewEnvelopeEncryptor(config EnvelopeConfig) (*EnvelopeEncryptor, error) {
	if config.KEKProvider == nil {
		return nil, errors.New("KEK provider is required")
	}

	cacheSize := config.DEKCacheSize
	if cacheSize <= 0 {
		cacheSize = 100
	}

	cacheTTL := config.DEKCacheTTL
	if cacheTTL <= 0 {
		cacheTTL = 5 * time.Minute
	}

	log := config.Logger
	if log == nil {
		log = logger.New(io.Discard)
	}

	return &EnvelopeEncryptor{
		kekProvider: config.KEKProvider,
		cache:       newDEKCache(cacheSize, cacheTTL),
		log:         log.With().Str("component", "envelope-encryptor").Logger(),
	}, nil
}

// envelopeAAD binds a version 2 envelope's parts to its version and to the
// KEK it names.
func envelopeAAD(part, kekID string) []byte {
	return []byte("unheaded/envelope/v2/" + part + "\x00" + kekID)
}

// Encrypt encrypts data using envelope encryption (version 2): a fresh data
// key seals the value with AES-256-GCM, and a key derived from the KEK and a
// fresh salt seals the data key, so the KEK itself seals nothing.
func (e *EnvelopeEncryptor) Encrypt(plaintext []byte) ([]byte, error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, fmt.Errorf("generate DEK: %w", err)
	}
	defer clear(dek)

	kekID := e.kekProvider.CurrentKEKID()
	kek, err := e.kekProvider.GetKEK(context.Background(), kekID)
	if err != nil {
		return nil, fmt.Errorf("get KEK: %w", err)
	}
	salt, err := randomSalt()
	if err != nil {
		return nil, err
	}
	wrap, err := valueKey(kek, salt, infoDEK)
	if err != nil {
		return nil, err
	}
	defer clear(wrap)

	data, err := sealGCM(dek, plaintext, envelopeAAD("data", kekID))
	if err != nil {
		return nil, err
	}
	wrapped, err := sealGCM(wrap, dek, envelopeAAD("dek", kekID))
	if err != nil {
		return nil, err
	}
	return json.Marshal(&Envelope{
		Version:      version2,
		KEKID:        kekID,
		KEKSalt:      base64.StdEncoding.EncodeToString(salt),
		EncryptedDEK: base64.StdEncoding.EncodeToString(wrapped),
		DataNonce:    base64.StdEncoding.EncodeToString(data[:gcmNonceSize]),
		Ciphertext:   base64.StdEncoding.EncodeToString(data[gcmNonceSize:]),
	})
}

// open2 opens a version 2 envelope.
func (e *EnvelopeEncryptor) open2(env *Envelope) ([]byte, error) {
	var parts [4][]byte
	for i, f := range []struct{ name, b64 string }{
		{"kek_salt", env.KEKSalt}, {"encrypted_dek", env.EncryptedDEK}, {"data_nonce", env.DataNonce}, {"ciphertext", env.Ciphertext},
	} {
		b, err := base64.StdEncoding.Strict().DecodeString(f.b64)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", f.name, err)
		}
		parts[i] = b
	}
	salt, wrapped, nonce, ciphertext := parts[0], parts[1], parts[2], parts[3]
	if len(salt) != saltSize || len(nonce) != gcmNonceSize {
		return nil, errOpen
	}

	// The whole wrapping is the cache's key: a changed salt, nonce or KEK
	// name must not find the key an unchanged envelope left there.
	cacheKey := "2|" + env.KEKSalt + "|" + env.EncryptedDEK + "|" + env.KEKID
	dek, ok := e.cache.Get(cacheKey)
	if !ok {
		kek, err := e.kekProvider.GetKEK(context.Background(), env.KEKID)
		if err != nil {
			return nil, fmt.Errorf("get KEK %s: %w", env.KEKID, err)
		}
		wrap, err := valueKey(kek, salt, infoDEK)
		if err != nil {
			return nil, err
		}
		defer clear(wrap)
		if dek, err = openGCM(wrap, wrapped, envelopeAAD("dek", env.KEKID)); err != nil {
			return nil, fmt.Errorf("decrypt DEK: %w", err)
		}
		e.cache.Set(cacheKey, dek)
	}
	plaintext, err := openGCM(dek, append(nonce, ciphertext...), envelopeAAD("data", env.KEKID))
	if err != nil {
		return nil, fmt.Errorf("decrypt data: %w", err)
	}
	return plaintext, nil
}

// Decrypt decrypts data using envelope encryption, version 2 or version 1
// (XChaCha20-Poly1305, read and no longer written).
func (e *EnvelopeEncryptor) Decrypt(ciphertext []byte) ([]byte, error) {
	ctx := context.Background()

	var envelope Envelope
	if err := json.Unmarshal(ciphertext, &envelope); err != nil {
		return nil, fmt.Errorf("unmarshal envelope: %w", err)
	}

	switch envelope.Version {
	case version2:
		return e.open2(&envelope)
	case 1:
	default:
		return nil, fmt.Errorf("%w: envelope version %d", ErrVersion, envelope.Version)
	}

	// Decode encrypted DEK
	encryptedDEKWithNonce, err := base64.StdEncoding.DecodeString(envelope.EncryptedDEK)
	if err != nil {
		return nil, fmt.Errorf("decode encrypted DEK: %w", err)
	}

	if len(encryptedDEKWithNonce) < chacha20poly1305.NonceSizeX {
		return nil, errors.New("encrypted DEK too short")
	}

	kekNonce := encryptedDEKWithNonce[:chacha20poly1305.NonceSizeX]
	encryptedDEK := encryptedDEKWithNonce[chacha20poly1305.NonceSizeX:]

	// Try to get DEK from cache
	cacheKey := base64.StdEncoding.EncodeToString(encryptedDEK)
	dek, ok := e.cache.Get(cacheKey)
	if !ok {
		// Get KEK and decrypt DEK
		kek, err := e.kekProvider.GetKEK(ctx, envelope.KEKID)
		if err != nil {
			return nil, fmt.Errorf("get KEK %s: %w", envelope.KEKID, err)
		}

		kekAEAD, err := chacha20poly1305.NewX(kek)
		if err != nil {
			return nil, err
		}

		dek, err = kekAEAD.Open(nil, kekNonce, encryptedDEK, nil)
		if err != nil {
			return nil, fmt.Errorf("decrypt DEK: %w", err)
		}

		// Cache the DEK
		e.cache.Set(cacheKey, dek)
	}

	// Decrypt data with DEK
	dataNonce, err := base64.StdEncoding.DecodeString(envelope.DataNonce)
	if err != nil {
		return nil, fmt.Errorf("decode data nonce: %w", err)
	}
	if len(dataNonce) != chacha20poly1305.NonceSizeX {
		return nil, errors.New("data nonce has the wrong length") // Open panics on one
	}

	encryptedData, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}

	dataAEAD, err := chacha20poly1305.NewX(dek)
	if err != nil {
		return nil, err
	}

	plaintext, err := dataAEAD.Open(nil, dataNonce, encryptedData, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt data: %w", err)
	}

	return plaintext, nil
}

// Envelope is the encrypted data structure.
type Envelope struct {
	// Version is the envelope format version.
	Version int `json:"version"`

	// KEKID is the ID of the KEK used to encrypt the DEK.
	KEKID string `json:"kek_id"`

	// KEKSalt is the salt of the key that wraps the DEK (base64; version 2).
	KEKSalt string `json:"kek_salt,omitempty"`

	// EncryptedDEK is the encrypted data encryption key (base64).
	EncryptedDEK string `json:"encrypted_dek"`

	// DataNonce is the nonce used for data encryption (base64).
	DataNonce string `json:"data_nonce"`

	// Ciphertext is the encrypted data (base64).
	Ciphertext string `json:"ciphertext"`
}

// dekCache caches decrypted DEKs for performance.
type dekCache struct {
	entries map[string]*dekCacheEntry
	maxSize int
	ttl     time.Duration
	mu      sync.RWMutex
}

type dekCacheEntry struct {
	dek       []byte
	expiresAt time.Time
}

func newDEKCache(maxSize int, ttl time.Duration) *dekCache {
	c := &dekCache{
		entries: make(map[string]*dekCacheEntry),
		maxSize: maxSize,
		ttl:     ttl,
	}

	// Start cleanup goroutine
	go c.cleanup()

	return c
}

func (c *dekCache) Get(key string) ([]byte, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}

	// Return a copy
	dek := make([]byte, len(entry.dek))
	copy(dek, entry.dek)
	return dek, true
}

func (c *dekCache) Set(key string, dek []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Evict if at capacity
	if len(c.entries) >= c.maxSize {
		// Remove oldest entry
		var oldestKey string
		var oldestTime time.Time
		for k, v := range c.entries {
			if oldestKey == "" || v.expiresAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}

	// Store a copy
	dekCopy := make([]byte, len(dek))
	copy(dekCopy, dek)

	c.entries[key] = &dekCacheEntry{
		dek:       dekCopy,
		expiresAt: time.Now().Add(c.ttl),
	}
}

func (c *dekCache) cleanup() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		c.mu.Lock()
		now := time.Now()
		for key, entry := range c.entries {
			if now.After(entry.expiresAt) {
				delete(c.entries, key)
			}
		}
		c.mu.Unlock()
	}
}

// LocalKEKProvider provides KEKs from local storage.
// This is suitable for development and single-node deployments.
type LocalKEKProvider struct {
	keys      map[string][]byte
	currentID string
	mu        sync.RWMutex
}

// NewLocalKEKProvider creates a new local KEK provider.
func NewLocalKEKProvider() (*LocalKEKProvider, error) {
	p := &LocalKEKProvider{
		keys: make(map[string][]byte),
	}

	// Generate initial KEK
	if _, err := p.RotateKEK(context.Background()); err != nil {
		return nil, err
	}

	return p, nil
}

// NewLocalKEKProviderWithKey creates a provider with an existing key.
func NewLocalKEKProviderWithKey(keyID string, key []byte) (*LocalKEKProvider, error) {
	if len(key) != 32 {
		return nil, errors.New("key must be 32 bytes")
	}

	keyCopy := make([]byte, 32)
	copy(keyCopy, key)

	return &LocalKEKProvider{
		keys:      map[string][]byte{keyID: keyCopy},
		currentID: keyID,
	}, nil
}

// GetKEK retrieves a KEK by ID.
func (p *LocalKEKProvider) GetKEK(ctx context.Context, keyID string) ([]byte, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	key, ok := p.keys[keyID]
	if !ok {
		return nil, fmt.Errorf("KEK not found: %s", keyID)
	}

	// Return a copy
	keyCopy := make([]byte, len(key))
	copy(keyCopy, key)
	return keyCopy, nil
}

// CurrentKEKID returns the ID of the current KEK.
func (p *LocalKEKProvider) CurrentKEKID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.currentID
}

// RotateKEK creates a new KEK and returns its ID.
func (p *LocalKEKProvider) RotateKEK(ctx context.Context) (string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}

	keyID := fmt.Sprintf("kek-%d", time.Now().UnixNano())

	p.mu.Lock()
	p.keys[keyID] = key
	p.currentID = keyID
	p.mu.Unlock()

	return keyID, nil
}

// DerivedKEKProvider derives KEKs from a master key.
// Each key ID is used as context for the derivation, and its prefix says
// which: "v2-" ids use HKDF-SHA-384, every other id HKDF-SHA3-256 as before
// version 2.
type DerivedKEKProvider struct {
	masterKey []byte
	currentID string
	idTime    int64 // Unix ns in currentID
	mu        sync.RWMutex
}

// NewDerivedKEKProvider creates a new derived KEK provider.
func NewDerivedKEKProvider(masterKey []byte) (*DerivedKEKProvider, error) {
	if len(masterKey) < 16 {
		return nil, errors.New("master key must be at least 16 bytes")
	}

	keyCopy := make([]byte, len(masterKey))
	copy(keyCopy, masterKey)

	p := &DerivedKEKProvider{masterKey: keyCopy}
	p.nextID()
	return p, nil
}

// GetKEK derives a KEK for the given ID.
func (p *DerivedKEKProvider) GetKEK(ctx context.Context, keyID string) ([]byte, error) {
	if strings.HasPrefix(keyID, "v2-") {
		return hkdf.Key(sha512.New384, p.masterKey, []byte(keyID), "kek-derivation", 32)
	}
	return hkdf.Key(sha3.New256, p.masterKey, []byte(keyID), "kek-derivation", 32)
}

// CurrentKEKID returns the current key ID.
func (p *DerivedKEKProvider) CurrentKEKID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.currentID
}

// RotateKEK creates a new key ID.
func (p *DerivedKEKProvider) RotateKEK(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.nextID()
	return p.currentID, nil
}

// nextID moves to an id not used before. The key is derived from the id, so
// one id twice (it was the time in seconds) is a rotation that changed
// nothing. Callers hold p.mu.
func (p *DerivedKEKProvider) nextID() {
	p.idTime = max(time.Now().UnixNano(), p.idTime+1)
	p.currentID = fmt.Sprintf("v2-%d", p.idTime)
}
