package main

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"memebot/internal/config"
	"memebot/internal/dexscreener"
	"memebot/internal/engine"
	"memebot/internal/gmgn"
	"memebot/internal/jupiter"
	"memebot/internal/risk"
	"memebot/internal/rugcheck"
	"memebot/internal/solana"
	"memebot/internal/store"
	"memebot/internal/telegram"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(cfg.StatePath)
	if err != nil {
		log.Fatalf("state: %v", err)
	}
	tg := &telegram.Bot{Token: cfg.TelegramToken, ChatID: cfg.TelegramChatID}
	jup := &jupiter.Client{BaseURL: cfg.JupiterBaseURL, APIKey: cfg.JupiterAPIKey}

	var exec engine.Executor = &engine.DryExecutor{Jup: jup, Slippage: cfg.SlippageBps}
	var rpc *solana.RPC
	var wallet *solana.Wallet
	if cfg.Mode == "live" {
		wallet, err = solana.LoadWallet(cfg.WalletPrivKey)
		if err != nil {
			log.Fatalf("wallet: %v", err)
		}
		rpc = &solana.RPC{URL: cfg.RPCURL}
		exec = &engine.LiveExecutor{Jup: jup, RPC: rpc, Wallet: wallet, Reserve: cfg.MinSOLReserveLamports, Slippage: cfg.SlippageBps}
	}

	eng := &engine.Engine{
		Cfg: cfg, Store: st, Jup: jup, Exec: exec, Notify: tg.Send,
		GMGN: &gmgn.Client{BaseURL: cfg.GMGNBaseURL, APIKey: cfg.GMGNAPIKey, Spacing: 400 * time.Millisecond},
		Rug:  &rugcheck.Client{BaseURL: cfg.RugcheckBaseURL},
		Dex:  &dexscreener.Client{BaseURL: cfg.DexBaseURL},
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go tg.Poll(ctx, func(cmd string, args []string) string {
		return handle(ctx, cmd, args, cfg, st, eng, rpc, wallet)
	})

	walletInfo := ""
	if wallet != nil {
		walletInfo = "\nWallet: " + wallet.Pub
	}
	tg.Send(fmt.Sprintf("🤖 Bot aktif. Mode: %s%s\nSOL/posisi: %.4f | Maks posisi: %d | TP %.0f%% | SL %.0f%% | Rugi harian maks %.4f SOL\n\n%s",
		strings.ToUpper(cfg.Mode), walletInfo, float64(cfg.SOLPerPositionLamports)/1e9, cfg.MaxOpenPositions,
		cfg.TakeProfitPct, cfg.StopLossPct, cfg.DailyMaxLossSOL, telegram.Help()))
	log.Printf("bot berjalan, mode=%s", cfg.Mode)

	eng.Run(ctx)
	tg.Send("🛑 Bot berhenti. Posisi terbuka TIDAK dijual otomatis selama bot mati.")
}

func handle(ctx context.Context, cmd string, args []string, cfg *config.Config, st *store.Store,
	eng *engine.Engine, rpc *solana.RPC, w *solana.Wallet) string {
	now := time.Now()
	switch cmd {
	case "/start", "/help":
		return telegram.Help()
	case "/pause":
		st.Update(func(s *store.State) { s.Paused = true })
		return "⏸ Pembelian baru dihentikan. Monitor TP/SL tetap berjalan."
	case "/resume":
		st.Update(func(s *store.State) { s.Paused = false })
		return "▶️ Pembelian dilanjutkan."
	case "/status":
		var b strings.Builder
		st.View(func(s *store.State) {
			day := now.In(cfg.Timezone).Format("2006-01-02")
			fmt.Fprintf(&b, "Mode: %s | Pause: %v\nPosisi: %d/%d\nPnL realisasi hari ini: %+.4f SOL\nRugi harian (incl. floating): %.4f / %.4f SOL",
				strings.ToUpper(cfg.Mode), s.Paused, len(s.Positions), cfg.MaxOpenPositions,
				float64(s.RealizedPnLOn(day, cfg.Timezone))/1e9, risk.DailyLossSOL(s, cfg, now), cfg.DailyMaxLossSOL)
			if s.HaltDay == day {
				b.WriteString("\n⛔ Batas rugi harian tercapai, beli dihentikan sampai besok.")
			}
		})
		if rpc != nil && w != nil {
			if bal, err := rpc.GetBalance(ctx, w.Pub); err == nil {
				fmt.Fprintf(&b, "\nSaldo wallet: %.4f SOL", float64(bal)/1e9)
			}
		}
		return b.String()
	case "/positions":
		var lines []string
		st.View(func(s *store.State) {
			for _, p := range s.Positions {
				pnl := 100 * (float64(p.LastValue)/float64(p.CostLamports) - 1)
				flag := ""
				if p.SellBlocked {
					flag = " ⛔jual-gagal"
				}
				lines = append(lines, fmt.Sprintf("• %s %+.1f%% (%s)%s\n  %s", p.Symbol, pnl,
					time.Since(p.OpenedAt).Round(time.Minute), flag, p.Mint))
			}
		})
		if len(lines) == 0 {
			return "Tidak ada posisi terbuka."
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n")
	case "/trades":
		var lines []string
		st.View(func(s *store.State) {
			for i := len(s.Trades) - 1; i >= 0 && len(lines) < 10; i-- {
				t := s.Trades[i]
				lines = append(lines, fmt.Sprintf("%s [%s] %+.4f SOL – %s", t.Symbol, t.Mode, float64(t.PnLLamports)/1e9, t.Reason))
			}
		})
		if len(lines) == 0 {
			return "Belum ada trade."
		}
		return strings.Join(lines, "\n")
	case "/sell":
		if len(args) != 1 {
			return "Format: /sell <mint>"
		}
		eng.ResetSellBlock(args[0])
		go eng.Close(context.WithoutCancel(ctx), args[0], "jual manual")
		return "⏳ Menjual " + args[0]
	case "/sellall":
		var mints []string
		st.View(func(s *store.State) {
			for m := range s.Positions {
				mints = append(mints, m)
			}
		})
		for _, m := range mints {
			eng.ResetSellBlock(m)
			go eng.Close(context.WithoutCancel(ctx), m, "jual manual (sellall)")
		}
		return fmt.Sprintf("⏳ Menjual %d posisi", len(mints))
	}
	return "Perintah tidak dikenal. /help"
}
