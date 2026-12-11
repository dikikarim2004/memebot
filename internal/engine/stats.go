package engine

import (
	"fmt"
	"strings"

	"memebot/internal/store"
)

type bucket struct {
	name                       string
	lo, hi                     float64 // menit, [lo, hi)
	n, wins                    int
	price, peak, trough, netSO float64
}

func (b *bucket) add(t store.Trade) {
	b.n++
	if t.PricePct > 0 {
		b.wins++
	}
	b.price += t.PricePct
	b.peak += t.PeakPct
	b.trough += t.TroughPct
	b.netSO += float64(t.PnLLamports) / 1e9
}

func (b *bucket) line() string {
	if b.n == 0 {
		return fmt.Sprintf("%s: -", b.name)
	}
	n := float64(b.n)
	return fmt.Sprintf("%s: %d trade | win %.0f%% | rata² harga %+.1f%% | puncak %+.1f%% | terendah %+.1f%% | bersih %+.4f SOL",
		b.name, b.n, 100*float64(b.wins)/n, b.price/n, b.peak/n, b.trough/n, b.netSO)
}

// TradeStats mengelompokkan trade berdasarkan umur token saat entry dan stage.
// "win" = harga jual > harga beli (sebelum fee & rent); "bersih" = PnL SOL termasuk fee/rent/refund.
// "puncak"/"terendah" = PnL harga tertinggi/terendah yang sempat terlihat monitor selama hold.
func TradeStats(trades []store.Trade, mode string) string {
	ages := []*bucket{
		{name: "<15m", lo: 0, hi: 15}, {name: "15–30m", lo: 15, hi: 30}, {name: "30–60m", lo: 30, hi: 60},
		{name: "1–2j", lo: 60, hi: 120}, {name: "2–3j", lo: 120, hi: 180}, {name: "≥3j", lo: 180, hi: 1e18},
	}
	stages := map[string]*bucket{}
	var order []string
	var all bucket
	all.name = "Semua"
	unknown := 0
	for _, t := range trades {
		if mode != "" && t.Mode != mode {
			continue
		}
		if t.SwapIn == 0 { // trade sebelum pencatatan analisis
			unknown++
			continue
		}
		all.add(t)
		for _, b := range ages {
			if t.EntryAgeMin >= b.lo && t.EntryAgeMin < b.hi {
				b.add(t)
				break
			}
		}
		st := t.Stage
		if st == "" {
			st = "trending"
		}
		if stages[st] == nil {
			stages[st] = &bucket{name: st}
			order = append(order, st)
		}
		stages[st].add(t)
	}
	var b strings.Builder
	label := "semua mode"
	if mode != "" {
		label = strings.ToUpper(mode)
	}
	fmt.Fprintf(&b, "📐 Statistik trade (%s)\n%s\n", label, all.line())
	b.WriteString("\nBerdasarkan umur token saat entry:\n")
	for _, x := range ages {
		b.WriteString(x.line() + "\n")
	}
	b.WriteString("\nBerdasarkan stage:\n")
	for _, k := range order {
		b.WriteString(stages[k].line() + "\n")
	}
	if unknown > 0 {
		fmt.Fprintf(&b, "\n(%d trade lama tanpa data analisis tidak dihitung)", unknown)
	}
	if all.n < 30 {
		b.WriteString("\n⚠️ Sampel < 30 trade: belum cukup untuk disimpulkan.")
	}
	return b.String()
}
