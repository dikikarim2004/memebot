package main

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"memebot/internal/config"
	"memebot/internal/dexscreener"
	"memebot/internal/engine"
	"memebot/internal/gmgn"
	"memebot/internal/jupiter"
	"memebot/internal/rugcheck"
	"memebot/internal/solana"
	"memebot/internal/store"
	"memebot/internal/telegram"
	"memebot/internal/wallets"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	envCfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	conf, err := config.NewHolder(envCfg, envCfg.SettingsPath)
	if err != nil {
		log.Fatalf("settings: %v", err)
	}
	cfg := conf.Get()
	st, err := store.Open(cfg.StatePath)
	if err != nil {
		log.Fatalf("state: %v", err)
	}

	wl, err := wallets.New(cfg.WalletsPath, cfg.WalletEncKey, cfg.WalletPrivKey)
	if err != nil {
		if cfg.Mode == "live" {
			log.Fatalf("wallet: %v", err)
		}
		log.Printf("peringatan wallet (mode dry, diabaikan): %v", err)
		if wl, err = wallets.New(cfg.WalletsPath, cfg.WalletEncKey, ""); err != nil {
			log.Fatalf("wallet: %v", err)
		}
	}

	tg := &telegram.Bot{Token: cfg.TelegramToken, ChatID: cfg.TelegramChatID}
	jup := &jupiter.Client{BaseURL: cfg.JupiterBaseURL, APIKey: cfg.JupiterAPIKey}

	var exec engine.Executor = &engine.DryExecutor{Jup: jup, Slippage: cfg.SlippageBps}
	var rpc *solana.RPC
	if cfg.Mode == "live" {
		rpc = &solana.RPC{URL: cfg.RPCURL}
		exec = &engine.LiveExecutor{Jup: jup, RPC: rpc, Wallets: wl, Conf: conf, Slippage: cfg.SlippageBps}
	}

	eng := &engine.Engine{
		Conf: conf, Store: st, Jup: jup, Exec: exec, Notify: tg.Send,
		GMGN: &gmgn.Client{BaseURL: cfg.GMGNBaseURL, APIKey: cfg.GMGNAPIKey, Spacing: 400 * time.Millisecond},
		Rug:  &rugcheck.Client{BaseURL: cfg.RugcheckBaseURL},
		Dex:  &dexscreener.Client{BaseURL: cfg.DexBaseURL},
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	a := &admin{ctx: ctx, conf: conf, st: st, eng: eng, rpc: rpc, wl: wl, tg: tg, mode: cfg.Mode}
	go tg.Poll(ctx, a.onMessage, a.onCallback)

	walletInfo := "\nWallet aktif: (belum ada)"
	if w := wl.Active(); w != nil {
		walletInfo = "\nWallet aktif: " + w.Pub
	}
	tg.SendMarkup(fmt.Sprintf("🤖 Bot aktif. Mode: %s%s\nSOL/posisi: %.4f | Maks posisi: %d | TP %.0f%% | SL %.0f%% | Rugi harian maks %.4f SOL\n\n%s",
		strings.ToUpper(cfg.Mode), walletInfo, float64(cfg.SOLPerPositionLamports)/1e9, cfg.MaxOpenPositions,
		cfg.TakeProfitPct, cfg.StopLossPct, cfg.DailyMaxLossSOL, telegram.Help()), mainKeyboard())
	log.Printf("bot berjalan, mode=%s", cfg.Mode)

	eng.Run(ctx)
	tg.Send("🛑 Bot berhenti. Posisi terbuka TIDAK dijual otomatis selama bot mati.")
}
