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
	Exec   Executor
	Notify func(string)

	tradeMu sync.Mutex // satu transaksi pada satu waktu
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
	now := time.Now()
	var blocked error
	e.Store.Update(func(s *store.State) { blocked = risk.CanOpen(s, e.cfg(), now) })
	if blocked != nil {
		return
	}

	toks, err := e.GMGN.TrendingSOL(ctx, e.cfg().GMGNRankInterval, e.cfg().GMGNRankExtraQS)
	if err != nil {
		log.Printf("gmgn trending: %v", err)
		return
	}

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
		return
	}

	// Filter tahap 1 (murah): likuiditas, volume 5 menit, umur pair.
	type scored struct {
		t gmgn.Token
		s dexscreener.Stats
	}
	var pass []scored
	for _, c := range cands {
		st := stats[c.Address]
		age := st.Age.Minutes()
		if !st.Found || st.LiquidityUSD < e.cfg().MinLiquidityUSD || st.Volume5mUSD < e.cfg().MinVolume5mUSD ||
			age < e.cfg().MinAgeMinutes || age > e.cfg().MaxAgeMinutes {
			continue
		}
		pass = append(pass, scored{c, st})
	}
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
		if !ok {
			log.Printf("tolak %s (%s): %s", p.t.Symbol, short(p.t.Address), reason)
			e.Store.Update(func(s *store.State) { s.Cooldown[p.t.Address] = time.Now().Add(e.cfg().CooldownPerToken) })
			continue
		}
		e.open(ctx, p.t, p.s, reason)
	}
}

// vet: RugCheck + GMGN security + simulasi beli-lalu-jual via Jupiter.
func (e *Engine) vet(ctx context.Context, mint string) (string, bool) {
	rc, err := e.Rug.Summary(ctx, mint)
	if err != nil {
		return "rugcheck error: " + err.Error(), false
	}
	if rc.ScoreNormalised > e.cfg().MaxRugcheckScore {
		return fmt.Sprintf("rugcheck score %.0f > %.0f", rc.ScoreNormalised, e.cfg().MaxRugcheckScore), false
	}
	if d := rc.DangerRisks(); e.cfg().RejectDangerRisk && len(d) > 0 {
		return "rugcheck danger: " + strings.Join(d, ", "), false
	}
	if _, err := e.GMGN.Security(ctx, mint); err != nil && e.cfg().RequireGMGNSec {
		return "gmgn security tidak tersedia: " + err.Error(), false
	}

	amt := strconv.FormatUint(e.cfg().SOLPerPositionLamports, 10)
	buy, err := e.Jup.GetOrder(ctx, jupiter.SOLMint, mint, amt, "", e.cfg().SlippageBps)
	if err != nil {
		return "jupiter beli: " + err.Error(), false
	}
	sell, err := e.Jup.GetOrder(ctx, mint, jupiter.SOLMint, buy.OutAmount, "", e.cfg().SlippageBps)
	if err != nil {
		return "jupiter jual (kemungkinan tidak bisa dijual): " + err.Error(), false
	}
	back, _ := sell.OutAmountUint()
	loss := 100 * (1 - float64(back)/float64(e.cfg().SOLPerPositionLamports))
	if loss > e.cfg().MaxRoundTripLoss {
		return fmt.Sprintf("rugi round-trip %.1f%% > %.1f%%", loss, e.cfg().MaxRoundTripLoss), false
	}
	return fmt.Sprintf("rugcheck %.0f, round-trip %.1f%%", rc.ScoreNormalised, loss), true
}

func (e *Engine) open(ctx context.Context, t gmgn.Token, st dexscreener.Stats, why string) {
	e.tradeMu.Lock()
	defer e.tradeMu.Unlock()

	amount, cost, sig, wallet, err := e.Exec.Buy(ctx, t.Address, e.cfg().SOLPerPositionLamports)
	if err != nil {
		e.Notify(fmt.Sprintf("❌ Gagal BELI %s (%s)\n%v", t.Symbol, short(t.Address), err))
		e.Store.Update(func(s *store.State) { s.Cooldown[t.Address] = time.Now().Add(e.cfg().CooldownPerToken) })
		return
	}
	e.Store.Update(func(s *store.State) {
		s.Positions[t.Address] = &store.Position{
			Mint: t.Address, Symbol: t.Symbol, Mode: e.Exec.Name(), Wallet: wallet, CostLamports: cost,
			TokenAmount: amount, OpenedAt: time.Now(), BuySig: sig, LastValue: cost,
		}
		s.Cooldown[t.Address] = time.Now().Add(e.cfg().CooldownPerToken)
	})
	e.Notify(fmt.Sprintf("🟢 BELI [%s] %s\nMint: %s\nModal: %s SOL\nLikuiditas: $%.0f | Vol 5m: $%.0f\nAlasan: %s\nTx: %s",
		strings.ToUpper(e.Exec.Name()), t.Symbol, t.Address, sol(cost), st.LiquidityUSD, st.Volume5mUSD, why, sig))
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
				e.Store.Update(func(s *store.State) {
					if sp := s.Positions[p.Mint]; sp != nil {
						sp.LastValue, sp.LastCheck = v, time.Now()
					}
				})
				pnl := 100 * (float64(v)/float64(p.CostLamports) - 1)
				switch {
				case pnl >= e.cfg().TakeProfitPct:
					reason = fmt.Sprintf("take profit %.1f%%", pnl)
				case pnl <= -e.cfg().StopLossPct:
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

	proceeds, sig, err := e.Exec.Sell(ctx, p.Wallet, p.Mint, p.TokenAmount)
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
	e.Store.Update(func(s *store.State) {
		delete(s.Positions, mint)
		s.Trades = append(s.Trades, store.Trade{
			Mint: p.Mint, Symbol: p.Symbol, Mode: p.Mode, Wallet: p.Wallet, Cost: p.CostLamports, Proceeds: proceeds,
			PnLLamports: pnl, Reason: reason, OpenedAt: p.OpenedAt, ClosedAt: time.Now(), SellSig: sig,
		})
	})
	icon := "🔴"
	if pnl > 0 {
		icon = "✅"
	}
	e.Notify(fmt.Sprintf("%s JUAL [%s] %s\nAlasan: %s\nModal: %s → Hasil: %s SOL\nPnL: %+.4f SOL (%+.1f%%)\nTx: %s",
		icon, strings.ToUpper(p.Mode), p.Symbol, reason, sol(p.CostLamports), sol(proceeds),
		float64(pnl)/1e9, 100*float64(pnl)/float64(p.CostLamports), sig))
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
