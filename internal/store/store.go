// Package store: state persisten berbasis file JSON (tulis atomik), aman untuk restart.
package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Position struct {
	Mint          string    `json:"mint"`
	Symbol        string    `json:"symbol"`
	Mode          string    `json:"mode"`
	Wallet        string    `json:"wallet,omitempty"` // kosong = wallet .env (posisi lama)
	CostLamports  uint64    `json:"cost_lamports"`
	SwapLamports  uint64    `json:"swap_lamports,omitempty"` // SOL yang benar-benar di-swap (dasar TP/SL)
	TokenAmount   string    `json:"token_amount"`
	OpenedAt      time.Time `json:"opened_at"`
	BuySig        string    `json:"buy_sig,omitempty"`
	LastValue     uint64    `json:"last_value_lamports"`
	LastCheck     time.Time `json:"last_check"`
	SellFailures  int       `json:"sell_failures"`
	SellBlocked   bool      `json:"sell_blocked"`
	PendingReason string    `json:"pending_reason,omitempty"`

	// Data analisis (posisi lama tidak memilikinya)
	EntryAgeMin float64 `json:"entry_age_min,omitempty"`
	Stage       string  `json:"stage,omitempty"`
	EntryLiqUSD float64 `json:"entry_liq_usd,omitempty"`
	EntryVol5m  float64 `json:"entry_vol5m_usd,omitempty"`
	PeakPct     float64 `json:"peak_pct,omitempty"`   // PnL harga tertinggi selama hold
	TroughPct   float64 `json:"trough_pct,omitempty"` // PnL harga terendah selama hold
}

// Basis: dasar perhitungan TP/SL = SOL yang di-swap, tanpa fee & rent token account.
// Posisi lama (sebelum field ini ada) memakai CostLamports.
func (p *Position) Basis() uint64 {
	if p.SwapLamports > 0 {
		return p.SwapLamports
	}
	return p.CostLamports
}

type Trade struct {
	Mint        string    `json:"mint"`
	Symbol      string    `json:"symbol"`
	Mode        string    `json:"mode"`
	Wallet      string    `json:"wallet,omitempty"`
	Cost        uint64    `json:"cost_lamports"`
	Proceeds    uint64    `json:"proceeds_lamports"`
	PnLLamports int64     `json:"pnl_lamports"`
	Reason      string    `json:"reason"`
	OpenedAt    time.Time `json:"opened_at"`
	ClosedAt    time.Time `json:"closed_at"`
	SellSig     string    `json:"sell_sig,omitempty"`
	RentRefund  uint64    `json:"rent_refund_lamports,omitempty"`
	CloseSig    string    `json:"close_sig,omitempty"`

	SwapIn      uint64  `json:"swap_lamports,omitempty"`
	PricePct    float64 `json:"price_pct,omitempty"`
	EntryAgeMin float64 `json:"entry_age_min,omitempty"`
	Stage       string  `json:"stage,omitempty"`
	EntryLiqUSD float64 `json:"entry_liq_usd,omitempty"`
	EntryVol5m  float64 `json:"entry_vol5m_usd,omitempty"`
	PeakPct     float64 `json:"peak_pct,omitempty"`
	TroughPct   float64 `json:"trough_pct,omitempty"`
}

type State struct {
	Paused    bool                 `json:"paused"`
	Positions map[string]*Position `json:"positions"`
	Trades    []Trade              `json:"trades"`
	Cooldown  map[string]time.Time `json:"cooldown"`
	// Halt: dipicu otomatis bila batas rugi harian tercapai; reset di pergantian hari.
	HaltDay string `json:"halt_day"`
}

type Store struct {
	mu   sync.Mutex
	path string
	s    State
}

func Open(path string) (*Store, error) {
	st := &Store{path: path, s: State{Positions: map[string]*Position{}, Cooldown: map[string]time.Time{}}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &st.s); err != nil {
		return nil, err
	}
	if st.s.Positions == nil {
		st.s.Positions = map[string]*Position{}
	}
	if st.s.Cooldown == nil {
		st.s.Cooldown = map[string]time.Time{}
	}
	return st, nil
}

// Update menjalankan fn di bawah lock lalu menyimpan state ke disk.
func (st *Store) Update(fn func(s *State)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(&st.s)
	if len(st.s.Trades) > 5000 {
		st.s.Trades = st.s.Trades[len(st.s.Trades)-5000:]
	}
	b, err := json.MarshalIndent(&st.s, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// View membaca state di bawah lock tanpa menyimpan.
func (st *Store) View(fn func(s *State)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(&st.s)
}

// RealizedPnLOn menghitung PnL realisasi (lamports) untuk satu hari di zona waktu loc.
func (s *State) RealizedPnLOn(day string, loc *time.Location) int64 {
	var sum int64
	for _, t := range s.Trades {
		if t.ClosedAt.In(loc).Format("2006-01-02") == day {
			sum += t.PnLLamports
		}
	}
	return sum
}
