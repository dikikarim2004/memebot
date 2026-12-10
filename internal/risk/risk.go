// Package risk: aturan apakah bot boleh membuka posisi baru.
package risk

import (
	"fmt"
	"time"

	"memebot/internal/config"
	"memebot/internal/store"
)

// CanOpen dipanggil di bawah lock store. Unrealized loss posisi terbuka ikut dihitung
// ke batas drawdown harian agar bot tidak terus membeli saat posisi sedang merah.
func CanOpen(s *store.State, c *config.Config, now time.Time) error {
	day := now.In(c.Timezone).Format("2006-01-02")
	if s.Paused {
		return fmt.Errorf("bot di-pause")
	}
	if s.HaltDay == day {
		return fmt.Errorf("batas rugi harian tercapai, berhenti beli sampai besok")
	}
	if len(s.Positions) >= c.MaxOpenPositions {
		return fmt.Errorf("slot posisi penuh (%d/%d)", len(s.Positions), c.MaxOpenPositions)
	}
	loss := DailyLossSOL(s, c, now)
	if loss >= c.DailyMaxLossSOL {
		s.HaltDay = day
		return fmt.Errorf("batas rugi harian tercapai (%.4f SOL)", loss)
	}
	return nil
}

// DailyLossSOL = rugi realisasi hari ini + rugi belum terealisasi posisi terbuka (nilai positif = rugi).
func DailyLossSOL(s *store.State, c *config.Config, now time.Time) float64 {
	day := now.In(c.Timezone).Format("2006-01-02")
	pnl := s.RealizedPnLOn(day, c.Timezone)
	for _, p := range s.Positions {
		if p.LastValue > 0 && p.LastValue < p.CostLamports {
			pnl -= int64(p.CostLamports - p.LastValue)
		}
	}
	if pnl >= 0 {
		return 0
	}
	return float64(-pnl) / 1e9
}
