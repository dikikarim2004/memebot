package solana

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestBuildCloseAccountsTx(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	w, _ := LoadWallet(Base58Encode(priv))
	acc := make([]byte, 32)
	acc[0] = 7
	bh := make([]byte, 32)
	bh[5] = 9
	out, err := w.BuildCloseAccountsTx(Base58Encode(bh), []TokenAccount{{Pubkey: Base58Encode(acc), Program: TokenProgram}})
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := base64.StdEncoding.DecodeString(out)
	if tx[0] != 1 {
		t.Fatal("jumlah signature harus 1")
	}
	msg := tx[65:]
	if !ed25519.Verify(pub, msg, tx[1:65]) {
		t.Fatal("signature tidak valid")
	}
	// header: 1 signer, 0 readonly signed, 1 readonly unsigned (program); 3 akun
	if msg[0] != 1 || msg[1] != 0 || msg[2] != 1 || msg[3] != 3 {
		t.Fatalf("header salah: %v", msg[:4])
	}
	keys := msg[4 : 4+96]
	if string(keys[:32]) != string(pub) || string(keys[32:64]) != string(acc) {
		t.Fatal("urutan akun salah")
	}
	prog, _ := Base58Decode(TokenProgram)
	if string(keys[64:96]) != string(prog) {
		t.Fatal("program id salah")
	}
	rest := msg[4+96:]
	if string(rest[:32]) != string(bh) {
		t.Fatal("blockhash salah")
	}
	ix := rest[32:]
	want := []byte{1, 2, 3, 1, 0, 0, 1, 9} // 1 instruksi; prog idx 2; 3 akun [1,0,0]; data [9]
	if string(ix) != string(want) {
		t.Fatalf("instruksi salah: %v", ix)
	}
	// ditandatangani ulang via signer umum tetap valid (wallet terdeteksi sebagai signer)
	if _, err := w.SignTransactionBase64(out); err != nil {
		t.Fatal(err)
	}
	if _, err := w.BuildCloseAccountsTx(Base58Encode(bh), []TokenAccount{{Pubkey: Base58Encode(acc), Program: "x"}}); err == nil {
		t.Fatal("program asing harus ditolak")
	}
}
