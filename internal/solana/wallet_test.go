package solana

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestBase58RoundTrip(t *testing.T) {
	for _, b := range [][]byte{{0, 0, 1, 2}, {255, 1}, make([]byte, 32)} {
		d, err := Base58Decode(Base58Encode(b))
		if err != nil || string(d) != string(b) {
			t.Fatalf("roundtrip gagal %v -> %v", b, d)
		}
	}
	// SOL mint adalah 32 byte
	d, _ := Base58Decode("So11111111111111111111111111111111111111112")
	if len(d) != 32 {
		t.Fatalf("panjang %d", len(d))
	}
}

func buildTx(signers [][]byte, versioned bool) []byte {
	msg := []byte{}
	if versioned {
		msg = append(msg, 0x80)
	}
	msg = append(msg, byte(len(signers)), 0, 0, byte(len(signers)+1))
	for _, s := range signers {
		msg = append(msg, s...)
	}
	msg = append(msg, make([]byte, 32)...) // program id dummy
	msg = append(msg, make([]byte, 40)...) // sisa message dummy
	tx := []byte{byte(len(signers))}
	tx = append(tx, make([]byte, 64*len(signers))...)
	return append(tx, msg...)
}

func TestSignV0AndLegacy(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	w, err := LoadWallet(Base58Encode(priv))
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	for _, v := range []bool{true, false} {
		raw := buildTx([][]byte{other, pub}, v) // wallet di slot ke-2
		out, err := w.SignTransactionBase64(base64.StdEncoding.EncodeToString(raw))
		if err != nil {
			t.Fatal(err)
		}
		tx, _ := base64.StdEncoding.DecodeString(out)
		msg := tx[1+2*64:]
		if !ed25519.Verify(pub, msg, tx[1+64:1+128]) {
			t.Fatalf("signature tidak valid (versioned=%v)", v)
		}
		if string(tx[1:65]) != string(make([]byte, 64)) {
			t.Fatal("slot signer lain ikut tertimpa")
		}
	}
	if _, err := w.SignTransactionBase64(base64.StdEncoding.EncodeToString(buildTx([][]byte{other}, true))); err == nil {
		t.Fatal("harus error jika wallet bukan signer")
	}
}
