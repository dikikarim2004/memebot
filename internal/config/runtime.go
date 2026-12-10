package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Holder menyimpan konfigurasi aktif secara atomik (copy-on-write) agar bisa
// diubah admin lewat Telegram tanpa data race dengan loop scanner/monitor.
type Holder struct {
	p    atomic.Pointer[Config]
	mu   sync.Mutex
	base Config // nilai dari .env, untuk reset
	path string // file override (JSON key -> nilai string)
}

// NewHolder memuat override dari file (jika ada) di atas nilai .env.
func NewHolder(c *Config, path string) (*Holder, error) {
	h := &Holder{base: *c, path: path}
	cur := *c
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		var ov map[string]string
		if err := json.Unmarshal(b, &ov); err != nil {
			return nil, fmt.Errorf("settings file rusak: %w", err)
		}
		for k, v := range ov {
			f := FieldByKey(k)
			if f == nil {
				continue // key tak dikenal diabaikan
			}
			if err := f.Set(&cur, v); err != nil {
				return nil, fmt.Errorf("override %s: %w", k, err)
			}
		}
		if err := cur.ValidateTrading(); err != nil {
			return nil, fmt.Errorf("override tidak valid: %w", err)
		}
	}
	h.p.Store(&cur)
	return h, nil
}

func (h *Holder) Get() *Config { return h.p.Load() }

// Set mengubah satu key editable, memvalidasi, lalu menyimpan override ke disk.
func (h *Holder) Set(key, val string) error {
	f := FieldByKey(key)
	if f == nil {
		return errors.New("key tidak bisa diubah: " + key)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	next := *h.Get()
	if err := f.Set(&next, strings.TrimSpace(val)); err != nil {
		return err
	}
	if err := next.ValidateTrading(); err != nil {
		return err
	}
	if err := h.save(&next); err != nil {
		return err
	}
	h.p.Store(&next)
	return nil
}

// Reset mengembalikan semua key editable ke nilai .env dan menghapus file override.
func (h *Holder) Reset() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := os.Remove(h.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b := h.base
	h.p.Store(&b)
	return nil
}

func (h *Holder) save(c *Config) error {
	ov := map[string]string{}
	for _, f := range Editable {
		if f.Get(c) != f.Get(&h.base) {
			ov[f.Key] = f.Get(c)
		}
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(ov, "", "  ")
	tmp := h.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.path)
}

// ValidateTrading memeriksa aturan yang sama seperti Load untuk parameter yang bisa diubah.
func (c *Config) ValidateTrading() error {
	switch {
	case c.SOLPerPositionLamports == 0:
		return errors.New("SOL_PER_POSITION harus > 0")
	case c.MaxOpenPositions < 1:
		return errors.New("MAX_OPEN_POSITIONS minimal 1")
	case c.TakeProfitPct <= 0:
		return errors.New("TAKE_PROFIT_PCT harus > 0")
	case c.StopLossPct <= 0 || c.StopLossPct >= 100:
		return errors.New("STOP_LOSS_PCT harus di antara 0 dan 100")
	case c.MaxHoldDuration <= 0:
		return errors.New("MAX_HOLD_DURATION harus > 0")
	case c.DailyMaxLossSOL <= 0:
		return errors.New("DAILY_MAX_LOSS_SOL harus > 0")
	case c.MinAgeMinutes < 0 || c.MaxAgeMinutes <= c.MinAgeMinutes:
		return errors.New("MAX_AGE_MINUTES harus lebih besar dari MIN_AGE_MINUTES (dan tidak negatif)")
	case c.MinLiquidityUSD < 0 || c.MinVolume5mUSD < 0 || c.MaxRugcheckScore < 0 || c.MaxRoundTripLoss < 0:
		return errors.New("nilai tidak boleh negatif")
	}
	return nil
}

type Kind int

const (
	KFloat Kind = iota
	KInt
	KBool
	KDur
	KSOL // input/tampilan dalam SOL, disimpan sebagai lamports
)

type Field struct {
	Key   string
	Label string
	Kind  Kind
	Hint  string
	get   func(c *Config) any
	set   func(c *Config, v any)
}

func (f *Field) Get(c *Config) string {
	switch v := f.get(c).(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case bool:
		return strconv.FormatBool(v)
	case time.Duration:
		return v.String()
	case uint64: // lamports
		return strconv.FormatFloat(float64(v)/1e9, 'f', -1, 64)
	}
	return ""
}

func (f *Field) Set(c *Config, s string) error {
	switch f.Kind {
	case KFloat:
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return fmt.Errorf("%s harus angka", f.Key)
		}
		f.set(c, v)
	case KInt:
		v, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("%s harus bilangan bulat", f.Key)
		}
		f.set(c, v)
	case KBool:
		v, err := strconv.ParseBool(s)
		if err != nil {
			return fmt.Errorf("%s harus true/false", f.Key)
		}
		f.set(c, v)
	case KDur:
		v, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("%s harus durasi, contoh 30m atau 2h", f.Key)
		}
		f.set(c, v)
	case KSOL:
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v < 0 {
			return fmt.Errorf("%s harus angka SOL ≥ 0", f.Key)
		}
		f.set(c, uint64(v*1e9))
	}
	return nil
}

func FieldByKey(k string) *Field {
	for i := range Editable {
		if Editable[i].Key == k {
			return &Editable[i]
		}
	}
	return nil
}

// Editable: daftar parameter yang boleh diubah admin lewat Telegram.
var Editable = []Field{
	{Key: "MIN_LIQUIDITY_USD", Label: "Min likuiditas (USD)", Kind: KFloat, Hint: "15000",
		get: func(c *Config) any { return c.MinLiquidityUSD }, set: func(c *Config, v any) { c.MinLiquidityUSD = v.(float64) }},
	{Key: "MIN_VOLUME_5M_USD", Label: "Min volume 5m (USD)", Kind: KFloat, Hint: "5000",
		get: func(c *Config) any { return c.MinVolume5mUSD }, set: func(c *Config, v any) { c.MinVolume5mUSD = v.(float64) }},
	{Key: "MIN_AGE_MINUTES", Label: "Min umur (menit)", Kind: KFloat, Hint: "10",
		get: func(c *Config) any { return c.MinAgeMinutes }, set: func(c *Config, v any) { c.MinAgeMinutes = v.(float64) }},
	{Key: "MAX_AGE_MINUTES", Label: "Max umur (menit)", Kind: KFloat, Hint: "1440",
		get: func(c *Config) any { return c.MaxAgeMinutes }, set: func(c *Config, v any) { c.MaxAgeMinutes = v.(float64) }},
	{Key: "MAX_RUGCHECK_SCORE", Label: "Max skor RugCheck", Kind: KFloat, Hint: "30",
		get: func(c *Config) any { return c.MaxRugcheckScore }, set: func(c *Config, v any) { c.MaxRugcheckScore = v.(float64) }},
	{Key: "REJECT_DANGER_RISK", Label: "Tolak risiko danger", Kind: KBool,
		get: func(c *Config) any { return c.RejectDangerRisk }, set: func(c *Config, v any) { c.RejectDangerRisk = v.(bool) }},
	{Key: "REQUIRE_GMGN_SECURITY", Label: "Wajib GMGN security", Kind: KBool,
		get: func(c *Config) any { return c.RequireGMGNSec }, set: func(c *Config, v any) { c.RequireGMGNSec = v.(bool) }},
	{Key: "MAX_ROUNDTRIP_LOSS_PCT", Label: "Max rugi round-trip (%)", Kind: KFloat, Hint: "10",
		get: func(c *Config) any { return c.MaxRoundTripLoss }, set: func(c *Config, v any) { c.MaxRoundTripLoss = v.(float64) }},
	{Key: "SOL_PER_POSITION", Label: "SOL per posisi", Kind: KSOL, Hint: "0.02",
		get: func(c *Config) any { return c.SOLPerPositionLamports }, set: func(c *Config, v any) { c.SOLPerPositionLamports = v.(uint64) }},
	{Key: "MAX_OPEN_POSITIONS", Label: "Max posisi terbuka", Kind: KInt, Hint: "3",
		get: func(c *Config) any { return c.MaxOpenPositions }, set: func(c *Config, v any) { c.MaxOpenPositions = v.(int) }},
	{Key: "TAKE_PROFIT_PCT", Label: "Take profit (%)", Kind: KFloat, Hint: "50",
		get: func(c *Config) any { return c.TakeProfitPct }, set: func(c *Config, v any) { c.TakeProfitPct = v.(float64) }},
	{Key: "STOP_LOSS_PCT", Label: "Stop loss (%)", Kind: KFloat, Hint: "25",
		get: func(c *Config) any { return c.StopLossPct }, set: func(c *Config, v any) { c.StopLossPct = v.(float64) }},
	{Key: "MAX_HOLD_DURATION", Label: "Max lama hold", Kind: KDur, Hint: "2h",
		get: func(c *Config) any { return c.MaxHoldDuration }, set: func(c *Config, v any) { c.MaxHoldDuration = v.(time.Duration) }},
	{Key: "DAILY_MAX_LOSS_SOL", Label: "Max rugi harian (SOL)", Kind: KFloat, Hint: "0.1",
		get: func(c *Config) any { return c.DailyMaxLossSOL }, set: func(c *Config, v any) { c.DailyMaxLossSOL = v.(float64) }},
	{Key: "MIN_SOL_RESERVE", Label: "Cadangan SOL min", Kind: KSOL, Hint: "0.02",
		get: func(c *Config) any { return c.MinSOLReserveLamports }, set: func(c *Config, v any) { c.MinSOLReserveLamports = v.(uint64) }},
}
