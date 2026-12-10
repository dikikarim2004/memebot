package solana

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
)

type Wallet struct {
	priv ed25519.PrivateKey
	Pub  string
}

// LoadWallet menerima secret key base58 64-byte (format export Phantom/Solflare).
func LoadWallet(b58 string) (*Wallet, error) {
	raw, err := Base58Decode(b58)
	if err != nil {
		return nil, err
	}
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("private key harus 64 byte, didapat %d", len(raw))
	}
	priv := ed25519.PrivateKey(raw)
	pub := priv.Public().(ed25519.PublicKey)
	if !bytes.Equal(pub, raw[32:]) {
		return nil, errors.New("private key tidak konsisten dengan public key-nya")
	}
	return &Wallet{priv: priv, Pub: Base58Encode(pub)}, nil
}

func readShortVec(b []byte) (val, n int, err error) {
	for i := 0; i < 3; i++ {
		if i >= len(b) {
			return 0, 0, errors.New("shortvec terpotong")
		}
		val |= int(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return val, i + 1, nil
		}
	}
	return 0, 0, errors.New("shortvec terlalu panjang")
}

// SignTransactionBase64 menandatangani transaksi serialized (legacy maupun v0)
// dari Jupiter. Slot signature diisi sesuai posisi public key wallet di
// daftar account key message (signer selalu berada di awal).
func (w *Wallet) SignTransactionBase64(txB64 string) (string, error) {
	tx, err := base64.StdEncoding.DecodeString(txB64)
	if err != nil {
		return "", err
	}
	nsig, off, err := readShortVec(tx)
	if err != nil {
		return "", err
	}
	sigStart := off
	msgStart := off + nsig*64
	if nsig < 1 || msgStart >= len(tx) {
		return "", errors.New("format transaksi tidak valid")
	}
	msg := tx[msgStart:]

	// Cari index signer: header message = [prefix versi?] numReqSig, roRS, roUS, lalu shortvec account keys.
	p := 0
	if msg[0]&0x80 != 0 { // versioned message
		p = 1
	}
	if p+3 > len(msg) {
		return "", errors.New("header message terpotong")
	}
	numReq := int(msg[p])
	p += 3
	nkeys, n, err := readShortVec(msg[p:])
	if err != nil {
		return "", err
	}
	p += n
	pub := w.priv.Public().(ed25519.PublicKey)
	idx := -1
	for i := 0; i < nkeys && i < numReq; i++ {
		s := p + i*32
		if s+32 > len(msg) {
			break
		}
		if bytes.Equal(msg[s:s+32], pub) {
			idx = i
			break
		}
	}
	if idx < 0 || idx >= nsig {
		return "", errors.New("wallet bot bukan signer di transaksi ini (cek parameter taker)")
	}
	sig := ed25519.Sign(w.priv, msg)
	copy(tx[sigStart+idx*64:], sig)
	return base64.StdEncoding.EncodeToString(tx), nil
}
