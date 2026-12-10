// Package wallets: multi-wallet. Wallet dari .env (WALLET_PRIVATE_KEY) + wallet
// hasil import lewat Telegram, disimpan terenkripsi AES-256-GCM di disk.
package wallets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"memebot/internal/solana"
)

const EnvName = "env"

type entry struct {
	Name string `json:"name"`
	Pub  string `json:"pub"`
	Enc  string `json:"enc"`
}

type fileFmt struct {
	Active  string  `json:"active"`
	Wallets []entry `json:"wallets"`
}

type Info struct {
	Name    string
	Pub     string
	Active  bool
	FromEnv bool
}

type Manager struct {
	mu      sync.RWMutex
	path    string
	aead    cipher.AEAD // nil jika WALLET_ENC_KEY kosong (import dinonaktifkan)
	envPub  string
	keys    map[string]*solana.Wallet // pub -> wallet
	entries []entry                   // urutan wallet import
	active  string
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)

func New(path, encKey, envPrivKey string) (*Manager, error) {
	m := &Manager{path: path, keys: map[string]*solana.Wallet{}}
	if encKey != "" {
		sum := sha256.Sum256([]byte(encKey))
		blk, _ := aes.NewCipher(sum[:])
		m.aead, _ = cipher.NewGCM(blk)
	}
	if envPrivKey != "" {
		w, err := solana.LoadWallet(envPrivKey)
		if err != nil {
			return nil, fmt.Errorf("WALLET_PRIVATE_KEY: %w", err)
		}
		m.envPub = w.Pub
		m.keys[w.Pub] = w
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		var f fileFmt
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, fmt.Errorf("file wallet rusak: %w", err)
		}
		if len(f.Wallets) > 0 && m.aead == nil {
			return nil, errors.New("ada wallet import tapi WALLET_ENC_KEY kosong")
		}
		for _, e := range f.Wallets {
			w, err := m.decrypt(e)
			if err != nil {
				return nil, fmt.Errorf("dekripsi wallet %s gagal (WALLET_ENC_KEY salah?): %w", e.Name, err)
			}
			m.keys[w.Pub] = w
			m.entries = append(m.entries, e)
		}
		if m.keys[f.Active] != nil {
			m.active = f.Active
		}
	}
	if m.active == "" {
		m.active = m.envPub
		if m.active == "" && len(m.entries) > 0 {
			m.active = m.entries[0].Pub
		}
	}
	return m, nil
}

func (m *Manager) decrypt(e entry) (*solana.Wallet, error) {
	raw, err := base64.StdEncoding.DecodeString(e.Enc)
	if err != nil {
		return nil, err
	}
	ns := m.aead.NonceSize()
	if len(raw) < ns {
		return nil, errors.New("ciphertext terlalu pendek")
	}
	pt, err := m.aead.Open(nil, raw[:ns], raw[ns:], []byte(e.Pub))
	if err != nil {
		return nil, err
	}
	w, err := solana.LoadWallet(string(pt))
	if err != nil {
		return nil, err
	}
	if w.Pub != e.Pub {
		return nil, errors.New("public key tidak cocok")
	}
	return w, nil
}

func (m *Manager) save() error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(fileFmt{Active: m.active, Wallets: m.entries}, "", "  ")
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

// Import menambahkan wallet dari private key base58 (64 byte).
func (m *Manager) Import(name, privB58 string) (string, error) {
	if m.aead == nil {
		return "", errors.New("import dinonaktifkan: set WALLET_ENC_KEY di .env lalu restart bot")
	}
	if !nameRe.MatchString(name) || name == EnvName {
		return "", errors.New("nama wallet hanya huruf/angka/_/-, maks 20 karakter, dan bukan 'env'")
	}
	w, err := solana.LoadWallet(privB58)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys[w.Pub] != nil {
		return "", errors.New("wallet ini sudah terdaftar")
	}
	for _, e := range m.entries {
		if e.Name == name {
			return "", errors.New("nama sudah dipakai")
		}
	}
	nonce := make([]byte, m.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := m.aead.Seal(nonce, nonce, []byte(privB58), []byte(w.Pub))
	m.entries = append(m.entries, entry{Name: name, Pub: w.Pub, Enc: base64.StdEncoding.EncodeToString(ct)})
	m.keys[w.Pub] = w
	if m.active == "" {
		m.active = w.Pub
	}
	if err := m.save(); err != nil {
		m.entries = m.entries[:len(m.entries)-1]
		delete(m.keys, w.Pub)
		return "", err
	}
	return w.Pub, nil
}

func (m *Manager) SetActive(pub string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys[pub] == nil {
		return errors.New("wallet tidak ditemukan")
	}
	prev := m.active
	m.active = pub
	if err := m.save(); err != nil {
		m.active = prev
		return err
	}
	return nil
}

// Remove menghapus wallet import. inUse = wallet masih punya posisi terbuka.
func (m *Manager) Remove(pub string, inUse bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case pub == m.envPub:
		return errors.New("wallet dari .env tidak bisa dihapus lewat Telegram")
	case pub == m.active:
		return errors.New("tidak bisa menghapus wallet aktif; aktifkan wallet lain dulu")
	case inUse:
		return errors.New("wallet masih punya posisi terbuka")
	}
	idx := -1
	for i, e := range m.entries {
		if e.Pub == pub {
			idx = i
		}
	}
	if idx < 0 {
		return errors.New("wallet tidak ditemukan")
	}
	old := m.entries
	m.entries = append(append([]entry{}, old[:idx]...), old[idx+1:]...)
	if err := m.save(); err != nil {
		m.entries = old
		return err
	}
	delete(m.keys, pub)
	return nil
}

func (m *Manager) Active() *solana.Wallet {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.keys[m.active]
}

func (m *Manager) Get(pub string) *solana.Wallet {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.keys[pub]
}

func (m *Manager) EnvPub() string { return m.envPub }

func (m *Manager) List() []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Info
	if m.envPub != "" {
		out = append(out, Info{Name: EnvName, Pub: m.envPub, Active: m.active == m.envPub, FromEnv: true})
	}
	for _, e := range m.entries {
		out = append(out, Info{Name: e.Name, Pub: e.Pub, Active: m.active == e.Pub})
	}
	return out
}
