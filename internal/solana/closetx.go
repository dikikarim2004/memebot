package solana

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
)

func shortVec(n int) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n == 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

// BuildCloseAccountsTx membuat transaksi legacy bertanda tangan yang menutup token
// account kosong milik wallet; rent dikembalikan ke wallet. Fee payer = wallet.
func (w *Wallet) BuildCloseAccountsTx(blockhash string, accts []TokenAccount) (string, error) {
	if len(accts) == 0 {
		return "", errors.New("tidak ada akun untuk ditutup")
	}
	bh, err := Base58Decode(blockhash)
	if err != nil || len(bh) != 32 {
		return "", errors.New("blockhash tidak valid")
	}
	owner := w.priv.Public().(ed25519.PublicKey)

	keys := [][]byte{owner} // 0: signer, writable (fee payer & penerima rent)
	for _, a := range accts {
		if a.Program != TokenProgram && a.Program != Token2022Program {
			return "", errors.New("program token tidak dikenal: " + a.Program)
		}
		k, err := Base58Decode(a.Pubkey)
		if err != nil || len(k) != 32 {
			return "", errors.New("alamat token account tidak valid")
		}
		keys = append(keys, k) // writable, non-signer
	}
	progIdx := map[string]int{}
	for _, a := range accts {
		if _, ok := progIdx[a.Program]; !ok {
			k, _ := Base58Decode(a.Program)
			progIdx[a.Program] = len(keys)
			keys = append(keys, k) // readonly, non-signer
		}
	}

	msg := []byte{1, 0, byte(len(progIdx))} // header
	msg = append(msg, shortVec(len(keys))...)
	for _, k := range keys {
		msg = append(msg, k...)
	}
	msg = append(msg, bh...)
	msg = append(msg, shortVec(len(accts))...)
	for i, a := range accts {
		msg = append(msg, byte(progIdx[a.Program]))
		msg = append(msg, shortVec(3)...)
		msg = append(msg, byte(1+i), 0, 0) // account, destination(owner), owner
		msg = append(msg, shortVec(1)...)
		msg = append(msg, 9) // CloseAccount
	}
	tx := append(shortVec(1), ed25519.Sign(w.priv, msg)...)
	return base64.StdEncoding.EncodeToString(append(tx, msg...)), nil
}
