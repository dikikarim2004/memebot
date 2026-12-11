// Package engine: loop scanner (cari & beli) dan loop monitor (TP/SL/timeout & jual).
package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"memebot/internal/config"
	"memebot/internal/dexscreener"
	"memebot/internal/gmgn"
	"memebot/internal/jupiter"
	"memebot/internal/risk"
	"memebot/internal/rugcheck"
	"memebot/internal/store"
)

const maxSellFailures = 5

type Engine struct {
	Conf   *config.Holder // konfigurasi aktif, bisa diubah lewat Telegram
	Store  *store.Store
	GMGN   *gmgn.Client
	Rug    *rugcheck.Client
	Dex    *dexscreener.Client
	Jup    *jupiter.Client
	Dry    Executor
	Live   Executor     // nil bila SOLANA_RPC_URL tidak diisi
	Notify func(string) // harus non-blocking (antrian Telegram)

	tradeMu sync.Mutex // satu transaksi pada satu waktu

	feedMu   sync.Mutex
	feed     feedStats
	lastFeed time.Time
}

// execFor memilih executor sesuai mode. Posisi terbuka selalu dijual dengan mode saat dibeli.
func (e *Engine) execFor(mode string) (Executor, error) {
	if mode == "live" {
		if e.Live == nil {
			return nil, errors.New("executor live tidak tersedia (SOLANA_RPC_URL kosong)")
		}
		return e.Live, nil
	}
	return e.Dry, nil
}

// cfg mengambil snapshot konfigurasi terbaru.
func (e *Engine) cfg() *config.Config { return e.Conf.Get() }

func sol(l uint64) string { return strconv.FormatFloat(float64(l)/1e9, 'f', 4, 64) }

func short(m string) string {
	if len(m) > 10 {
		return m[:4] + "…" + m[len(m)-4:]
	}
	return m
}

func (e *Engine) Run(ctx context.Context) {
	go e.loop(ctx, e.cfg().MonitorInterval, e.monitor)
	e.loop(ctx, e.cfg().ScanInterval, e.scan)
}

func (e *Engine) loop(ctx context.Context, every time.Duration, fn func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("panic: %v", r)
					e.Notify(fmt.Sprintf("⚠️ panic dipulihkan: %v", r))
				}
			}()
			c, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			fn(c)
		}()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ---------------- SCAN ----------------

func (e *Engine) scan(ctx context.Context) {
	defer e.maybeFeed()
	now := time.Now()
	var blocked error
	e.Store.Update(func(s *store.State) { blocked = risk.CanOpen(s, e.cfg(), now) })
	if blocked != nil {
		e.feedNote(func(f *feedStats) { f.blocked = blocked.Error() })
		return
	}
	e.feedNote(func(f *feedStats) { f.scans++; f.blocked = "" })

	var toks []gmgn.Token
	var err error
	src := "GMGN trending " + e.cfg().GMGNRankInterval
	if st := e.cfg().GMGNStages; len(st) > 0 {
		src = "GMGN trenches " + strings.Join(st, ",")
		toks, err = e.GMGN.Trenches(ctx, st)
	} else {
		toks, err = e.GMGN.TrendingSOL(ctx, e.cfg().GMGNRankInterval, e.cfg().GMGNRankExtraQS)
	}
	if err != nil {
		log.Printf("%s: %v", src, err)
		e.feedNote(func(f *feedStats) { f.addError(src + ": " + err.Error()) })
		return
	}
	e.feedNote(func(f *feedStats) { f.source = src; f.fetched += len(toks) })

	var cands []gmgn.Token
	e.Store.View(func(s *store.State) {
		for _, t := range toks {
			if t.Address == jupiter.SOLMint || s.Positions[t.Address] != nil {
				continue
			}
			if until, ok := s.Cooldown[t.Address]; ok && now.Before(until) {
				continue
			}
			cands = append(cands, t)
		}
	})
	e.feedNote(func(f *feedStats) { f.fresh += len(cands) })
	if len(cands) == 0 {
		return
	}
	addrs := make([]string, len(cands))
	for i, c := range cands {
		addrs[i] = c.Address
	}
	stats, err := e.Dex.Stats(ctx, addrs)
	if err != nil {
		log.Printf("dexscreener: %v", err)
		e.feedNote(func(f *feedStats) { f.addError("dexscreener: " + err.Error()) })
		return
	}

	// Filter tahap 1 (murah): likuiditas, volume 5 menit, umur pair.
	type scored struct {
		t gmgn.Token
		s dexscreener.Stats
	}
	var pass []scored
	dexFail := map[string]int{}
	for _, c := range cands {
		st := stats[c.Address]
		age := st.Age.Minutes()
		switch {
		case !st.Found:
			dexFail["tidak ada di DexScreener"]++
		case st.LiquidityUSD < e.cfg().MinLiquidityUSD:
			dexFail["likuiditas rendah"]++
		case st.Volume5mUSD < e.cfg().MinVolume5mUSD:
			dexFail["volume 5m rendah"]++
		case age < e.cfg().MinAgeMinutes:
			dexFail["terlalu baru"]++
		case age > e.cfg().MaxAgeMinutes:
			dexFail["terlalu tua"]++
		default:
			pass = append(pass, scored{c, st})
		}
	}
	e.feedNote(func(f *feedStats) {
		f.dexPass += len(pass)
		for k, v := range dexFail {
			f.dexFail[k] += v
		}
	})
	sort.Slice(pass, func(i, j int) bool { return pass[i].s.Volume5mUSD > pass[j].s.Volume5mUSD })

	// Filter tahap 2 (mahal): keamanan & simulasi round-trip, lalu beli.
	for _, p := range pass {
		if ctx.Err() != nil {
			return
		}
		var stop error
		e.Store.Update(func(s *store.State) { stop = risk.CanOpen(s, e.cfg(), time.Now()) })
		if stop != nil {
			return
		}
		reason, ok := e.vet(ctx, p.t.Address)
		e.feedNote(func(f *feedStats) { f.addItem(p.t, p.s, reason, ok) })
		if !ok {
			log.Printf("tolak %s (%s): %s", p.t.Symbol, short(p.t.Address), reason)
			e.Store.Update(func(s *store.State) { s.Cooldown[p.t.Address] = time.Now().Add(e.cfg().CooldownPerToken) })
			continue
		}
		e.open(ctx, p.t, p.s, reason)
	}
}

// vet: RugCheck (laporan lengkap) + GMGN security + simulasi beli-lalu-jual via Jupiter.
// Semua cek anti-rug dievaluasi sekaligus agar alasan penolakan lengkap.
func (e *Engine) vet(ctx context.Context, mint string) (string, bool) {
	c := e.cfg()
	rc, err := e.Rug.Report(ctx, mint)
	if err != nil {
		return "FAIL: rugcheck error: " + err.Error(), false
	}
	var metrics, fails []string

	authTxt := func(known, enabled bool) string {
		switch {
		case !known:
			return "unknown"
		case enabled:
			return "ENABLED"
		}
		return "disabled"
	}
	metrics = append(metrics, "mint authority "+authTxt(rc.MintKnown, rc.MintEnabled),
		"freeze authority "+authTxt(rc.FreezeKnown, rc.FreezeEnabled))
	if c.RequireMintDisabled && (!rc.MintKnown || rc.MintEnabled) {
		fails = append(fails, "mint authority "+authTxt(rc.MintKnown, rc.MintEnabled)+" (wajib disabled)")
	}
	if c.RequireFreezeDisabled && (!rc.FreezeKnown || rc.FreezeEnabled) {
		fails = append(fails, "freeze authority "+authTxt(rc.FreezeKnown, rc.FreezeEnabled)+" (wajib disabled)")
	}

	if top, excl, ok := rc.Top10Pct(); ok {
		metrics = append(metrics, fmt.Sprintf("Top 10 %.2f%% (ex-pool, %d akun pool dikecualikan)", top, excl))
		if c.MaxTop10HolderPct < 100 && top > c.MaxTop10HolderPct {
			fails = append(fails, fmt.Sprintf("top-10 holders own %.2f%% (maximum %.0f%%)", top, c.MaxTop10HolderPct))
		}
	} else {
		metrics = append(metrics, "Top 10 n/a")
		if c.MaxTop10HolderPct < 100 {
			fails = append(fails, "data top holder tidak tersedia")
		}
	}

	if lp, ok := rc.LPLockedPct(); ok {
		metrics = append(metrics, fmt.Sprintf("LP locked %.2f%%", lp))
		if c.MinLPLockedPct > 0 && lp < c.MinLPLockedPct {
			fails = append(fails, fmt.Sprintf("LP locked %.2f%% (minimum %.0f%%)", lp, c.MinLPLockedPct))
		}
	} else {
		metrics = append(metrics, "LP locked n/a")
		if c.MinLPLockedPct > 0 {
			fails = append(fails, "data LP tidak tersedia")
		}
	}

	if rc.GraphInsidersDetected != nil {
		n := *rc.GraphInsidersDetected
		metrics = append(metrics, fmt.Sprintf("insiders %d", n))
		if c.MaxInsiders >= 0 && n > c.MaxInsiders {
			fails = append(fails, fmt.Sprintf("insiders %d (maximum %d)", n, c.MaxInsiders))
		}
	} else {
		metrics = append(metrics, "insiders n/a")
		if c.MaxInsiders >= 0 {
			fails = append(fails, "data insiders tidak tersedia")
		}
	}

	metrics = append(metrics, fmt.Sprintf("score %.0f", rc.ScoreNormalised))
	if rc.ScoreNormalised > c.MaxRugcheckScore {
		fails = append(fails, fmt.Sprintf("rugcheck score %.0f (maximum %.0f)", rc.ScoreNormalised, c.MaxRugcheckScore))
	}
	if d := rc.DangerRisks(); c.RejectDangerRisk && len(d) > 0 {
		fails = append(fails, "danger: "+strings.Join(d, ", "))
	}

	detail := func(prefix string, extra ...string) string {
		parts := append(append(append([]string{}, metrics...), fails...), extra...)
		return prefix + strings.Join(parts, "; ") + "; source=RugCheck public API; checkedAt=" + time.Now().UTC().Format("2006-01-02T15:04:05Z")
	}
	if len(fails) > 0 {
		return detail("FAIL: "), false
	}

	if _, err := e.GMGN.Security(ctx, mint); err != nil && c.RequireGMGNSec {
		return detail("FAIL: ", "gmgn security tidak tersedia: "+err.Error()), false
	}

	amt := strconv.FormatUint(c.SOLPerPositionLamports, 10)
	buy, err := e.Jup.GetOrder(ctx, jupiter.SOLMint, mint, amt, "", c.SlippageBps)
	if err != nil {
		return detail("FAIL: ", "jupiter beli: "+err.Error()), false
	}
	sell, err := e.Jup.GetOrder(ctx, mint, jupiter.SOLMint, buy.OutAmount, "", c.SlippageBps)
	if err != nil {
		return detail("FAIL: ", "jupiter jual (kemungkinan tidak bisa dijual): "+err.Error()), false
	}
	back, _ := sell.OutAmountUint()
	loss := 100 * (1 - float64(back)/float64(c.SOLPerPositionLamports))
	if loss > c.MaxRoundTripLoss {
		return detail("FAIL: ", fmt.Sprintf("round-trip %.1f%% (maximum %.1f%%)", loss, c.MaxRoundTripLoss)), false
	}
	return detail("PASS: ", fmt.Sprintf("round-trip %.1f%%", loss)), true
}

func (e *Engine) open(ctx context.Context, t gmgn.Token, st dexscreener.Stats, why string) {
	e.tradeMu.Lock()
	defer e.tradeMu.Unlock()

	mode := e.cfg().Mode
	swapIn := e.cfg().SOLPerPositionLamports
	ex, err := e.execFor(mode)
	if err != nil {
		e.Notify("❌ Gagal BELI " + t.Symbol + ": " + err.Error())
		return
	}
	amount, cost, sig, wallet, err := ex.Buy(ctx, t.Address, swapIn)
	if err != nil {
		e.Notify(fmt.Sprintf("❌ Gagal BELI %s (%s)\n%v", t.Symbol, short(t.Address), err))
		e.Store.Update(func(s *store.State) { s.Cooldown[t.Address] = time.Now().Add(e.cfg().CooldownPerToken) })
		return
	}
	e.Store.Update(func(s *store.State) {
		s.Positions[t.Address] = &store.Position{
			Mint: t.Address, Symbol: t.Symbol, Mode: ex.Name(), Wallet: wallet, CostLamports: cost,
			SwapLamports: swapIn, TokenAmount: amount, OpenedAt: time.Now(), BuySig: sig, LastValue: swapIn,
			EntryAgeMin: st.Age.Minutes(), Stage: t.Stage, EntryLiqUSD: st.LiquidityUSD, EntryVol5m: st.Volume5mUSD,
		}
		s.Cooldown[t.Address] = time.Now().Add(e.cfg().CooldownPerToken)
	})
	e.feedNote(func(f *feedStats) { f.bought++ })
	e.Notify(fmt.Sprintf("🟢 BELI [%s] %s\nMint: %s\nSwap: %s SOL | Total keluar (incl. fee & rent): %s SOL\nLikuiditas: $%.0f | Vol 5m: $%.0f\nAnti-rug: %s\nTx: %s",
		strings.ToUpper(ex.Name()), t.Symbol, t.Address, sol(swapIn), sol(cost), st.LiquidityUSD, st.Volume5mUSD, why, sig))
}

// ---------------- MONITOR ----------------

func (e *Engine) monitor(ctx context.Context) {
	var pos []store.Position
	e.Store.View(func(s *store.State) {
		for _, p := range s.Positions {
			pos = append(pos, *p)
		}
	})
	for _, p := range pos {
		if ctx.Err() != nil {
			return
		}
		if p.SellBlocked {
			continue
		}
		reason := p.PendingReason
		if reason == "" {
			o, err := e.Jup.GetOrder(ctx, p.Mint, jupiter.SOLMint, p.TokenAmount, "", e.cfg().SlippageBps)
			if err != nil {
				log.Printf("quote %s: %v", p.Symbol, err)
				if time.Since(p.OpenedAt) > e.cfg().MaxHoldDuration {
					reason = "timeout (quote gagal)"
				} else {
					continue
				}
			} else {
				v, _ := o.OutAmountUint()
				pnl := 100 * (float64(v)/float64(p.Basis()) - 1) // basis = SOL yang di-swap
				e.Store.Update(func(s *store.State) {
					if sp := s.Positions[p.Mint]; sp != nil {
						sp.LastValue, sp.LastCheck = v, time.Now()
						if pnl > sp.PeakPct {
							sp.PeakPct = pnl
						}
						if pnl < sp.TroughPct {
							sp.TroughPct = pnl
						}
					}
				})
				switch {
				case pnl >= e.cfg().TakeProfitPct:
					reason = fmt.Sprintf("take profit %.1f%%", pnl)
				case e.cfg().StopLossEnabled && pnl <= -e.cfg().StopLossPct:
					reason = fmt.Sprintf("stop loss %.1f%%", pnl)
				case time.Since(p.OpenedAt) > e.cfg().MaxHoldDuration:
					reason = fmt.Sprintf("timeout %s (%.1f%%)", e.cfg().MaxHoldDuration, pnl)
				}
			}
		}
		if reason != "" {
			e.Close(ctx, p.Mint, reason)
		}
	}
}

// Close menjual satu posisi. Dipanggil oleh monitor maupun perintah manual Telegram.
func (e *Engine) Close(ctx context.Context, mint, reason string) error {
	e.tradeMu.Lock()
	defer e.tradeMu.Unlock()

	var p store.Position
	var ok bool
	e.Store.View(func(s *store.State) {
		if sp := s.Positions[mint]; sp != nil {
			p, ok = *sp, true
		}
	})
	if !ok {
		return errors.New("posisi tidak ditemukan")
	}

	ex, err := e.execFor(p.Mode)
	if err != nil {
		e.Notify("⚠️ Gagal JUAL " + p.Symbol + ": " + err.Error())
		return err
	}
	proceeds, sig, err := ex.Sell(ctx, p.Wallet, p.Mint, p.TokenAmount)
	if err != nil && !errors.Is(err, ErrNoBalance) {
		var fails int
		e.Store.Update(func(s *store.State) {
			if sp := s.Positions[mint]; sp != nil {
				sp.SellFailures++
				sp.PendingReason = reason // retry di tick berikutnya dengan quote baru
				if sp.SellFailures >= maxSellFailures {
					sp.SellBlocked = true
				}
				fails = sp.SellFailures
			}
		})
		msg := fmt.Sprintf("⚠️ Gagal JUAL %s (%d/%d): %v", p.Symbol, fails, maxSellFailures, err)
		if fails >= maxSellFailures {
			msg += "\n⛔ Auto-sell dihentikan untuk posisi ini. Pakai /sell " + p.Mint + " untuk coba manual."
		}
		e.Notify(msg)
		return err
	}
	if errors.Is(err, ErrNoBalance) {
		reason += " (saldo token 0 di wallet)"
	}

	pnl := int64(proceeds) - int64(p.CostLamports)
	pricePct := 100 * (float64(proceeds)/float64(p.Basis()) - 1)
	closedAt := time.Now()
	e.Store.Update(func(s *store.State) {
		delete(s.Positions, mint)
		s.Trades = append(s.Trades, store.Trade{
			Mint: p.Mint, Symbol: p.Symbol, Mode: p.Mode, Wallet: p.Wallet, Cost: p.CostLamports, Proceeds: proceeds,
			PnLLamports: pnl, Reason: reason, OpenedAt: p.OpenedAt, ClosedAt: closedAt, SellSig: sig,
			SwapIn: p.Basis(), PricePct: pricePct, EntryAgeMin: p.EntryAgeMin, Stage: p.Stage,
			EntryLiqUSD: p.EntryLiqUSD, EntryVol5m: p.EntryVol5m, PeakPct: p.PeakPct, TroughPct: p.TroughPct,
		})
	})
	icon := "🔴"
	if pnl > 0 {
		icon = "✅"
	}
	e.Notify(fmt.Sprintf("%s JUAL [%s] %s\nAlasan: %s\nSwap: %s SOL → Hasil: %s SOL (%+.1f%%)\nPnL bersih (incl. fee & rent): %+.4f SOL dari total keluar %s SOL\nTx: %s",
		icon, strings.ToUpper(p.Mode), p.Symbol, reason, sol(p.Basis()), sol(proceeds), pricePct,
		float64(pnl)/1e9, sol(p.CostLamports), sig))

	// Tutup token account kosong (hanya live). Dijalankan setelah notifikasi jual,
	// masih di bawah tradeMu agar perhitungan saldo transaksi berikutnya tidak tercampur refund rent.
	if closer, ok := ex.(AccountCloser); ok && e.cfg().CloseTokenAccount {
		refund, csig, cerr := closer.CloseEmpty(ctx, p.Wallet, p.Mint)
		if refund > 0 {
			e.Store.Update(func(s *store.State) {
				for i := len(s.Trades) - 1; i >= 0; i-- {
					if t := &s.Trades[i]; t.Mint == p.Mint && t.ClosedAt.Equal(closedAt) {
						t.RentRefund, t.CloseSig = refund, csig
						t.PnLLamports += int64(refund)
						break
					}
				}
			})
			e.Notify(fmt.Sprintf("♻️ Token account %s ditutup, rent kembali +%s SOL\nPnL bersih setelah refund: %+.4f SOL\nTx: %s",
				p.Symbol, sol(refund), float64(pnl+int64(refund))/1e9, csig))
		} else if cerr != nil {
			e.Notify(fmt.Sprintf("⚠️ Gagal menutup token account %s: %v", p.Symbol, cerr))
		}
	}
	return nil
}

// ResetSellBlock dipakai perintah /sell manual.
func (e *Engine) ResetSellBlock(mint string) {
	e.Store.Update(func(s *store.State) {
		if sp := s.Positions[mint]; sp != nil {
			sp.SellBlocked, sp.SellFailures = false, 0
		}
	})
}
