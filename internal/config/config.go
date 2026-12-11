// Package config memuat konfigurasi dari environment variable.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Mode string // "dry" atau "live"

	// Kredensial
	GMGNAPIKey     string
	JupiterAPIKey  string
	RPCURL         string
	WalletPrivKey  string // base58, hanya dibutuhkan untuk mode live
	TelegramToken  string
	TelegramChatID int64

	// Endpoint (bisa di-override tanpa rebuild)
	GMGNBaseURL     string
	JupiterBaseURL  string
	RugcheckBaseURL string
	DexBaseURL      string

	// Scanner
	ScanInterval     time.Duration
	GMGNRankInterval string // 1m/5m/1h/6h/24h
	GMGNRankExtraQS  string // query string tambahan mentah, verifikasi nama param di docs GMGN
	MinLiquidityUSD  float64
	MinVolume5mUSD   float64
	MinAgeMinutes    float64
	MaxAgeMinutes    float64
	MaxRugcheckScore float64 // score_normalised maksimum (lebih tinggi = lebih berisiko)
	RejectDangerRisk bool
	RequireGMGNSec   bool    // fail-closed: tolak token jika cek security GMGN gagal
	MaxRoundTripLoss float64 // % rugi maksimum simulasi beli lalu jual langsung (deteksi honeypot/pajak/likuiditas tipis)

	// Filter anti-rug (data: RugCheck /v1/tokens/{mint}/report)
	RequireMintDisabled   bool
	RequireFreezeDisabled bool
	MaxTop10HolderPct     float64 // 100 = nonaktif
	MinLPLockedPct        float64 // 0 = nonaktif
	MaxInsiders           int     // -1 = nonaktif (graphInsidersDetected)

	// Sumber kandidat GMGN: kosong = trending (/v1/market/rank),
	// isi = trenches (/v1/trenches) untuk stage terpilih.
	GMGNStages []string

	FeedInterval time.Duration // ringkasan screening ke Telegram; 0 = nonaktif

	// Trading & risiko
	SOLPerPositionLamports uint64
	MaxOpenPositions       int
	TakeProfitPct          float64
	StopLossPct            float64
	StopLossEnabled        bool // false = posisi tidak dijual saat menyentuh stop loss
	CloseTokenAccount      bool // tutup token account kosong setelah jual (rent kembali)
	MaxHoldDuration        time.Duration
	DailyMaxLossSOL        float64
	MinSOLReserveLamports  uint64
	SlippageBps            int // 0 = biarkan Jupiter RTSE menentukan
	MonitorInterval        time.Duration
	CooldownPerToken       time.Duration
	Timezone               *time.Location

	StatePath    string
	SettingsPath string // override konfigurasi dari Telegram
	WalletsPath  string // wallet hasil import (terenkripsi)
	WalletEncKey string // passphrase enkripsi wallet import
}

func Load() (*Config, error) {
	c := &Config{}
	var errs []string
	get := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	num := func(k, def string) float64 {
		v, err := strconv.ParseFloat(get(k, def), 64)
		if err != nil {
			errs = append(errs, k+" bukan angka")
		}
		return v
	}
	dur := func(k, def string) time.Duration {
		d, err := time.ParseDuration(get(k, def))
		if err != nil {
			errs = append(errs, k+" bukan durasi valid (contoh 30s, 5m)")
		}
		return d
	}

	c.Mode = strings.ToLower(get("MODE", "dry"))
	c.GMGNAPIKey = get("GMGN_API_KEY", "")
	c.JupiterAPIKey = get("JUPITER_API_KEY", "")
	c.RPCURL = get("SOLANA_RPC_URL", "")
	c.WalletPrivKey = get("WALLET_PRIVATE_KEY", "")
	c.TelegramToken = get("TELEGRAM_BOT_TOKEN", "")
	chat, err := strconv.ParseInt(get("TELEGRAM_CHAT_ID", "0"), 10, 64)
	if err != nil {
		errs = append(errs, "TELEGRAM_CHAT_ID bukan angka")
	}
	c.TelegramChatID = chat

	c.GMGNBaseURL = strings.TrimRight(get("GMGN_BASE_URL", "https://openapi.gmgn.ai"), "/")
	c.JupiterBaseURL = strings.TrimRight(get("JUPITER_BASE_URL", "https://api.jup.ag/swap/v2"), "/")
	c.RugcheckBaseURL = strings.TrimRight(get("RUGCHECK_BASE_URL", "https://api.rugcheck.xyz/v1"), "/")
	c.DexBaseURL = strings.TrimRight(get("DEXSCREENER_BASE_URL", "https://api.dexscreener.com"), "/")

	c.ScanInterval = dur("SCAN_INTERVAL", "30s")
	c.GMGNRankInterval = get("GMGN_RANK_INTERVAL", "5m")
	c.GMGNRankExtraQS = get("GMGN_RANK_EXTRA_QUERY", "")
	c.MinLiquidityUSD = num("MIN_LIQUIDITY_USD", "15000")
	c.MinVolume5mUSD = num("MIN_VOLUME_5M_USD", "5000")
	c.MinAgeMinutes = num("MIN_AGE_MINUTES", "10")
	c.MaxAgeMinutes = num("MAX_AGE_MINUTES", "1440")
	c.MaxRugcheckScore = num("MAX_RUGCHECK_SCORE", "30")
	c.RejectDangerRisk = get("REJECT_DANGER_RISK", "true") == "true"
	c.RequireGMGNSec = get("REQUIRE_GMGN_SECURITY", "true") == "true"
	c.MaxRoundTripLoss = num("MAX_ROUNDTRIP_LOSS_PCT", "10")
	c.RequireMintDisabled = get("REQUIRE_MINT_AUTH_DISABLED", "true") == "true"
	c.RequireFreezeDisabled = get("REQUIRE_FREEZE_AUTH_DISABLED", "true") == "true"
	c.MaxTop10HolderPct = num("MAX_TOP10_HOLDER_PCT", "100")
	c.MinLPLockedPct = num("MIN_LP_LOCKED_PCT", "0")
	c.MaxInsiders = int(num("MAX_INSIDERS", "-1"))
	if st, err := ParseStages(get("GMGN_STAGES", "")); err != nil {
		errs = append(errs, err.Error())
	} else {
		c.GMGNStages = st
	}
	c.FeedInterval = dur("FEED_INTERVAL", "5m")

	sol := num("SOL_PER_POSITION", "0.02")
	c.SOLPerPositionLamports = uint64(sol * 1e9)
	c.MaxOpenPositions = int(num("MAX_OPEN_POSITIONS", "3"))
	c.TakeProfitPct = num("TAKE_PROFIT_PCT", "50")
	c.StopLossPct = num("STOP_LOSS_PCT", "25")
	c.StopLossEnabled = get("STOP_LOSS_ENABLED", "true") == "true"
	c.CloseTokenAccount = get("CLOSE_TOKEN_ACCOUNT", "true") == "true"
	c.MaxHoldDuration = dur("MAX_HOLD_DURATION", "2h")
	c.DailyMaxLossSOL = num("DAILY_MAX_LOSS_SOL", "0.1")
	c.MinSOLReserveLamports = uint64(num("MIN_SOL_RESERVE", "0.02") * 1e9)
	c.SlippageBps = int(num("SLIPPAGE_BPS", "0"))
	c.MonitorInterval = dur("MONITOR_INTERVAL", "5s")
	c.CooldownPerToken = dur("TOKEN_COOLDOWN", "6h")
	tz, err := time.LoadLocation(get("TIMEZONE", "Asia/Jakarta"))
	if err != nil {
		errs = append(errs, "TIMEZONE tidak dikenal")
		tz = time.UTC
	}
	c.Timezone = tz
	c.StatePath = get("STATE_PATH", "./data/state.json")
	c.SettingsPath = get("SETTINGS_PATH", "./data/settings.json")
	c.WalletsPath = get("WALLETS_PATH", "./data/wallets.json")
	c.WalletEncKey = get("WALLET_ENC_KEY", "")

	if c.Mode != "dry" && c.Mode != "live" {
		errs = append(errs, "MODE harus dry atau live")
	}
	if c.GMGNAPIKey == "" {
		errs = append(errs, "GMGN_API_KEY wajib diisi")
	}
	if c.TelegramToken == "" || c.TelegramChatID == 0 {
		errs = append(errs, "TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID wajib diisi")
	}
	if c.Mode == "live" {
		if c.WalletPrivKey == "" && c.WalletEncKey == "" {
			errs = append(errs, "mode live butuh WALLET_PRIVATE_KEY atau WALLET_ENC_KEY (untuk wallet import via Telegram)")
		}
		if c.RPCURL == "" {
			errs = append(errs, "SOLANA_RPC_URL wajib untuk mode live")
		}
	}
	if c.SOLPerPositionLamports == 0 || c.MaxOpenPositions < 1 || c.TakeProfitPct <= 0 || c.StopLossPct <= 0 || c.StopLossPct >= 100 {
		errs = append(errs, "parameter trading tidak valid (SOL_PER_POSITION, MAX_OPEN_POSITIONS, TAKE_PROFIT_PCT, STOP_LOSS_PCT)")
	}
	if len(errs) == 0 {
		if err := c.ValidateTrading(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("konfigurasi tidak valid:\n- %s", strings.Join(errs, "\n- "))
	}
	return c, nil
}
