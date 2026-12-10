package engine

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"memebot/internal/config"
	"memebot/internal/jupiter"
	"memebot/internal/solana"
	"memebot/internal/wallets"
)

// Executor memisahkan mode dry run dan live; logika lain di engine identik.
type Executor interface {
	// Buy memakai wallet aktif dan mengembalikan public key wallet yang dipakai.
	Buy(ctx context.Context, mint string, lamports uint64) (tokenAmount string, cost uint64, sig, wallet string, err error)
	// Sell memakai wallet yang dulu membeli posisi (wallet kosong = wallet .env).
	Sell(ctx context.Context, wallet, mint, amount string) (proceeds uint64, sig string, err error)
	Name() string
}

// ---- Dry run: memakai quote Jupiter tanpa taker (fee & price impact sudah termasuk) ----

type DryExecutor struct {
	Jup      *jupiter.Client
	Slippage int
}

func (d *DryExecutor) Name() string { return "dry" }

func (d *DryExecutor) Buy(ctx context.Context, mint string, lamports uint64) (string, uint64, string, string, error) {
	o, err := d.Jup.GetOrder(ctx, jupiter.SOLMint, mint, strconv.FormatUint(lamports, 10), "", d.Slippage)
	if err != nil {
		return "", 0, "", "", err
	}
	return o.OutAmount, lamports, "DRY", "", nil
}

func (d *DryExecutor) Sell(ctx context.Context, _, mint, amount string) (uint64, string, error) {
	o, err := d.Jup.GetOrder(ctx, mint, jupiter.SOLMint, amount, "", d.Slippage)
	if err != nil {
		return 0, "", err
	}
	v, err := o.OutAmountUint()
	return v, "DRY", err
}

// ---- Live: /order dengan taker -> tanda tangan lokal -> /execute ----

type LiveExecutor struct {
	Jup      *jupiter.Client
	RPC      *solana.RPC
	Wallets  *wallets.Manager
	Conf     *config.Holder // MIN_SOL_RESERVE dibaca saat transaksi (bisa diubah via Telegram)
	Slippage int
}

func (l *LiveExecutor) Name() string { return "live" }

func (l *LiveExecutor) swap(ctx context.Context, w *solana.Wallet, in, out, amount string) (string, error) {
	o, err := l.Jup.GetOrder(ctx, in, out, amount, w.Pub, l.Slippage)
	if err != nil {
		return "", err
	}
	signed, err := w.SignTransactionBase64(o.Transaction)
	if err != nil {
		return "", err
	}
	r, err := l.Jup.Execute(ctx, signed, o.RequestID)
	if err != nil {
		return "", err
	}
	return r.Signature, nil
}

func (l *LiveExecutor) Buy(ctx context.Context, mint string, lamports uint64) (string, uint64, string, string, error) {
	w := l.Wallets.Active()
	if w == nil {
		return "", 0, "", "", errors.New("belum ada wallet aktif; import wallet lewat menu Wallet")
	}
	before, err := l.RPC.GetBalance(ctx, w.Pub)
	if err != nil {
		return "", 0, "", "", fmt.Errorf("cek saldo SOL: %w", err)
	}
	if before < lamports+l.Conf.Get().MinSOLReserveLamports {
		return "", 0, "", "", fmt.Errorf("saldo SOL kurang: %.4f SOL", float64(before)/1e9)
	}
	tokBefore, err := l.RPC.GetTokenBalance(ctx, w.Pub, mint)
	if err != nil {
		return "", 0, "", "", err
	}
	sig, err := l.swap(ctx, w, jupiter.SOLMint, mint, strconv.FormatUint(lamports, 10))
	if err != nil {
		return "", 0, "", "", err
	}
	// Tunggu saldo token terbaca di RPC (commitment confirmed).
	var got *big.Int
	for i := 0; i < 15; i++ {
		time.Sleep(2 * time.Second)
		tb, err := l.RPC.GetTokenBalance(ctx, w.Pub, mint)
		if err == nil && tb.Cmp(tokBefore) > 0 {
			got = new(big.Int).Sub(tb, tokBefore)
			break
		}
	}
	if got == nil {
		return "", 0, sig, w.Pub, errors.New("swap terkirim (" + sig + ") tapi saldo token belum terbaca; cek manual")
	}
	after, err := l.RPC.GetBalance(ctx, w.Pub)
	cost := lamports
	if err == nil && before > after {
		cost = before - after // biaya riil termasuk fee & rent token account
	}
	return got.String(), cost, sig, w.Pub, nil
}

func (l *LiveExecutor) Sell(ctx context.Context, wallet, mint, _ string) (uint64, string, error) {
	if wallet == "" {
		wallet = l.Wallets.EnvPub()
	}
	w := l.Wallets.Get(wallet)
	if w == nil {
		return 0, "", errors.New("wallet posisi ini tidak ditemukan: " + wallet)
	}
	bal, err := l.RPC.GetTokenBalance(ctx, w.Pub, mint)
	if err != nil {
		return 0, "", err
	}
	if bal.Sign() == 0 {
		return 0, "", ErrNoBalance
	}
	before, err := l.RPC.GetBalance(ctx, w.Pub)
	if err != nil {
		return 0, "", err
	}
	sig, err := l.swap(ctx, w, mint, jupiter.SOLMint, bal.String())
	if err != nil {
		return 0, "", err
	}
	var after uint64
	for i := 0; i < 15; i++ {
		time.Sleep(2 * time.Second)
		a, err := l.RPC.GetBalance(ctx, w.Pub)
		if err == nil && a != before {
			after = a
			break
		}
	}
	if after > before {
		return after - before, sig, nil
	}
	return 0, sig, nil
}

var ErrNoBalance = errors.New("saldo token 0")
