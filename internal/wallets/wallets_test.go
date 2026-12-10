package wallets

import (
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"testing"

	"memebot/internal/solana"
)

func key() string {
	_, p, _ := ed25519.GenerateKey(rand.Reader)
	return solana.Base58Encode(p)
}

func TestImportPersistActive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.json")
	envK := key()
	m, err := New(path, "rahasia", envK)
	if err != nil {
		t.Fatal(err)
	}
	envPub := m.Active().Pub
	pub, err := m.Import("utama", key())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Import("utama", key()); err == nil {
		t.Fatal("nama duplikat harus ditolak")
	}
	if err := m.SetActive(pub); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(pub, false); err == nil {
		t.Fatal("wallet aktif tidak boleh dihapus")
	}
	// muat ulang dari disk
	m2, err := New(path, "rahasia", envK)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Active().Pub != pub || len(m2.List()) != 2 {
		t.Fatal("state wallet tidak tersimpan benar")
	}
	if _, err := New(path, "salah", envK); err == nil {
		t.Fatal("passphrase salah harus gagal")
	}
	m2.SetActive(envPub)
	if err := m2.Remove(pub, true); err == nil {
		t.Fatal("wallet dengan posisi terbuka tidak boleh dihapus")
	}
	if err := m2.Remove(pub, false); err != nil {
		t.Fatal(err)
	}
	if err := m2.Remove(envPub, false); err == nil {
		t.Fatal("wallet env tidak boleh dihapus")
	}
}

func TestImportDisabledWithoutKey(t *testing.T) {
	m, _ := New(filepath.Join(t.TempDir(), "w.json"), "", "")
	if _, err := m.Import("a", key()); err == nil {
		t.Fatal("harus ditolak tanpa WALLET_ENC_KEY")
	}
}
