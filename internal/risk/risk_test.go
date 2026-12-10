package risk

import (
	"testing"
	"time"

	"memebot/internal/config"
	"memebot/internal/store"
)

func TestDailyLimit(t *testing.T) {
	c := &config.Config{MaxOpenPositions: 2, DailyMaxLossSOL: 0.1, Timezone: time.UTC}
	now := time.Now()
	s := &store.State{Positions: map[string]*store.Position{}}
	if err := CanOpen(s, c, now); err != nil {
		t.Fatal(err)
	}
	s.Trades = append(s.Trades, store.Trade{PnLLamports: -60_000_000, ClosedAt: now})
	s.Positions["a"] = &store.Position{CostLamports: 100_000_000, LastValue: 50_000_000}
	if err := CanOpen(s, c, now); err == nil || s.HaltDay == "" {
		t.Fatal("harus berhenti: rugi 0.06 realisasi + 0.05 floating > 0.1")
	}
	s2 := &store.State{Positions: map[string]*store.Position{"a": {}, "b": {}}}
	if CanOpen(s2, c, now) == nil {
		t.Fatal("harus menolak saat slot penuh")
	}
}
