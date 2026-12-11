package config

import (
	"path/filepath"
	"testing"
	"time"
)

func base() *Config {
	return &Config{SOLPerPositionLamports: 20_000_000, MaxOpenPositions: 3, TakeProfitPct: 50, StopLossPct: 25,
		MaxHoldDuration: 2 * time.Hour, DailyMaxLossSOL: 0.1, MinAgeMinutes: 10, MaxAgeMinutes: 1440,
		MinSOLReserveLamports: 20_000_000, RejectDangerRisk: true, StopLossEnabled: true, CloseTokenAccount: true}
}

func TestHolderSetPersistReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	h, err := NewHolder(base(), path)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"SOL_PER_POSITION": "0.05", "MAX_HOLD_DURATION": "45m", "REJECT_DANGER_RISK": "false", "MAX_OPEN_POSITIONS": "5"} {
		if err := h.Set(k, v); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
	}
	for k, v := range map[string]string{"STOP_LOSS_PCT": "150", "MAX_AGE_MINUTES": "5", "MAX_OPEN_POSITIONS": "x", "TIMEZONE": "UTC"} {
		if h.Set(k, v) == nil {
			t.Fatalf("%s=%s seharusnya ditolak", k, v)
		}
	}
	h2, err := NewHolder(base(), path)
	if err != nil {
		t.Fatal(err)
	}
	c := h2.Get()
	if c.SOLPerPositionLamports != 50_000_000 || c.MaxHoldDuration != 45*time.Minute || c.RejectDangerRisk || c.MaxOpenPositions != 5 || c.StopLossPct != 25 {
		t.Fatalf("override tidak termuat benar: %+v", c)
	}
	if err := h2.Reset(); err != nil {
		t.Fatal(err)
	}
	h3, _ := NewHolder(base(), path)
	if h3.Get().SOLPerPositionLamports != 20_000_000 || h2.Get().MaxOpenPositions != 3 {
		t.Fatal("reset gagal")
	}
}

func TestStagesAndNewFields(t *testing.T) {
	if _, err := ParseStages("new_creation,foo"); err == nil {
		t.Fatal("stage tak dikenal harus ditolak")
	}
	st, _ := ParseStages(" completed , new_creation,completed")
	if len(st) != 2 {
		t.Fatal(st)
	}
	h, _ := NewHolder(base(), filepath.Join(t.TempDir(), "s.json"))
	h.base.Mode, h.Get().Mode = "dry", "dry"
	if err := h.Set("GMGN_STAGES", "near_completion,completed"); err != nil {
		t.Fatal(err)
	}
	if err := h.Set("DRY_RUN", "false"); err == nil {
		t.Fatal("live tanpa RPC harus ditolak")
	}
	if h.Set("FEED_INTERVAL", "30s") == nil || h.Set("FEED_INTERVAL", "0s") != nil || h.Set("MAX_TOP10_HOLDER_PCT", "101") == nil || h.Set("MAX_INSIDERS", "-2") == nil {
		t.Fatal("validasi field baru salah")
	}
}
