package engine

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"memebot/internal/dexscreener"
	"memebot/internal/gmgn"
)

const maxFeedItems = 8

// feedStats: ringkasan screening sejak feed terakhir. Diisi di scan, dikirim
// lewat Notify (antrian non-blocking) sehingga tidak memperlambat screening/swap.
type feedStats struct {
	scans, fetched, fresh, dexPass, vetted, passed, bought int
	source, blocked                                        string
	dexFail                                                map[string]int
	errors                                                 []string
	items                                                  []string
}

func (f *feedStats) addItem(t gmgn.Token, st dexscreener.Stats, detail string, ok bool) {
	f.vetted++
	icon := "❌ BLOCKED"
	if ok {
		f.passed++
		icon = "✅ PASS"
	}
	stage := ""
	if t.Stage != "" {
		stage = " [" + t.Stage + "]"
	}
	line := fmt.Sprintf("%s %s%s\n%s\nLiq $%.0f | Vol5m $%.0f | Umur %s\n%s",
		icon, t.Symbol, stage, t.Address, st.LiquidityUSD, st.Volume5mUSD, st.Age.Round(time.Minute), detail)
	f.items = append(f.items, line)
	if len(f.items) > maxFeedItems {
		f.items = f.items[len(f.items)-maxFeedItems:]
	}
}

func (f *feedStats) addError(msg string) {
	f.errors = append(f.errors, msg)
	if len(f.errors) > 5 {
		f.errors = f.errors[len(f.errors)-5:]
	}
}

func (e *Engine) feedNote(fn func(f *feedStats)) {
	e.feedMu.Lock()
	if e.feed.dexFail == nil {
		e.feed.dexFail = map[string]int{}
	}
	fn(&e.feed)
	e.feedMu.Unlock()
}

// maybeFeed mengirim ringkasan bila FEED_INTERVAL sudah lewat. Hanya menyusun teks
// lalu memanggil Notify (non-blocking).
func (e *Engine) maybeFeed() {
	every := e.cfg().FeedInterval
	if every <= 0 {
		return
	}
	e.feedMu.Lock()
	if e.lastFeed.IsZero() {
		e.lastFeed = time.Now()
	}
	if time.Since(e.lastFeed) < every {
		e.feedMu.Unlock()
		return
	}
	f := e.feed
	since := time.Since(e.lastFeed).Round(time.Minute)
	e.feed = feedStats{dexFail: map[string]int{}}
	e.lastFeed = time.Now()
	e.feedMu.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "🔎 Feed screening (%s terakhir) [%s]\n", since, strings.ToUpper(e.cfg().Mode))
	if f.blocked != "" {
		fmt.Fprintf(&b, "⏸ Screening tidak berjalan: %s\n", f.blocked)
	}
	if f.source != "" {
		fmt.Fprintf(&b, "Sumber: %s\n", f.source)
	}
	fmt.Fprintf(&b, "Scan: %d | Token didapat: %d | Baru (bukan cooldown/posisi): %d\nLolos DexScreener: %d | Dicek anti-rug: %d | Lolos semua: %d | Dibeli: %d\n",
		f.scans, f.fetched, f.fresh, f.dexPass, f.vetted, f.passed, f.bought)
	if len(f.dexFail) > 0 {
		keys := make([]string, 0, len(f.dexFail))
		for k := range f.dexFail {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s %d", k, f.dexFail[k]))
		}
		b.WriteString("Gugur di DexScreener: " + strings.Join(parts, ", ") + "\n")
	}
	if n := len(f.errors); n > 0 {
		fmt.Fprintf(&b, "⚠️ Error terakhir: %s\n", f.errors[n-1])
	}
	for _, it := range f.items {
		b.WriteString("\n" + it + "\n")
	}
	msg := b.String()
	if len(msg) > 4000 { // batas pesan Telegram 4096 karakter; potong di batas rune UTF-8
		n := 4000
		for n > 0 && !utf8.ValidString(msg[:n]) {
			n--
		}
		msg = msg[:n] + "…"
	}
	e.Notify(msg)
}
