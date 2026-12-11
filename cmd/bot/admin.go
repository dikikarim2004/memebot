package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"memebot/internal/config"
	"memebot/internal/engine"
	"memebot/internal/risk"
	"memebot/internal/solana"
	"memebot/internal/store"
	"memebot/internal/telegram"
	"memebot/internal/wallets"
)

// Teks tombol footer (reply keyboard).
const (
	bStatus  = "📊 Status"
	bPos     = "📈 Posisi"
	bTrades  = "🧾 Trades"
	bPause   = "⏸ Pause"
	bResume  = "▶️ Resume"
	bSellAll = "💰 Jual Semua"
	bConfig  = "⚙️ Konfigurasi"
	bWallet  = "👛 Wallet"
	bHelp    = "❓ Bantuan"
	bStats   = "📐 Statistik"
)

var buttonCmd = map[string]string{
	bStatus: "/status", bPos: "/positions", bTrades: "/trades", bPause: "/pause", bResume: "/resume",
	bSellAll: "/sellall", bConfig: "/config", bWallet: "/wallet", bHelp: "/help", bStats: "/stats",
}

func mainKeyboard() map[string]any {
	return telegram.ReplyKeyboard([][]string{
		{bStatus, bPos, bTrades},
		{bPause, bResume, bSellAll},
		{bConfig, bWallet, bStats},
		{bHelp},
	})
}

const pendImport = "#import"

type admin struct {
	ctx  context.Context
	conf *config.Holder
	st   *store.Store
	eng  *engine.Engine
	rpc  *solana.RPC
	wl   *wallets.Manager
	tg   *telegram.Bot

	mu      sync.Mutex
	pending string // key config yang ditunggu nilainya, atau pendImport
}

func (a *admin) setPending(p string) {
	a.mu.Lock()
	a.pending = p
	a.mu.Unlock()
}

func (a *admin) takePending() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.pending
	a.pending = ""
	return p
}

// ---------------- pesan teks ----------------

func (a *admin) onMessage(m telegram.Message) {
	text := m.Text
	if c, ok := buttonCmd[text]; ok {
		text = c
	}
	if strings.HasPrefix(text, "/") {
		p := a.takePending() // perintah apa pun membatalkan input yang ditunggu
		f := strings.Fields(text)
		cmd := strings.ToLower(strings.SplitN(f[0], "@", 2)[0])
		if cmd == "/cancel" {
			if p == "" {
				a.tg.Send("Tidak ada input yang ditunggu.")
			} else {
				a.tg.Send("Dibatalkan.")
			}
			return
		}
		a.command(cmd, f[1:])
		return
	}
	switch p := a.takePending(); {
	case p == pendImport:
		a.doImport(m)
	case p != "":
		a.applyConfig(p, text)
	default:
		a.tg.SendMarkup("Gunakan tombol di bawah atau /help.", mainKeyboard())
	}
}

func (a *admin) command(cmd string, args []string) {
	switch cmd {
	case "/start", "/help":
		a.tg.SendMarkup(telegram.Help(), mainKeyboard())
	case "/pause":
		a.st.Update(func(s *store.State) { s.Paused = true })
		a.tg.Send("⏸ Pembelian baru dihentikan. Monitor TP/SL tetap berjalan.")
	case "/resume":
		a.st.Update(func(s *store.State) { s.Paused = false })
		a.tg.Send("▶️ Pembelian dilanjutkan.")
	case "/status":
		a.tg.Send(a.status())
	case "/positions":
		a.positions()
	case "/trades":
		a.tg.Send(a.trades())
	case "/sell":
		if len(args) != 1 {
			a.tg.Send("Format: /sell <mint>")
			return
		}
		a.sell(args[0])
	case "/sellall":
		n := len(a.openMints())
		if n == 0 {
			a.tg.Send("Tidak ada posisi terbuka.")
			return
		}
		a.tg.SendMarkup(fmt.Sprintf("Jual SEMUA %d posisi sekarang?", n), telegram.Inline(
			[]telegram.Btn{{Text: "✅ Ya, jual semua", Data: "sellall:yes"}, {Text: "✖️ Batal", Data: "cancel"}}))
	case "/stats":
		mode := ""
		if len(args) == 1 && (args[0] == "dry" || args[0] == "live") {
			mode = args[0]
		}
		a.tg.SendMarkup(a.statsText(mode), statsMarkup())
	case "/config":
		a.tg.SendMarkup(a.configText(), a.configMarkup())
	case "/wallet":
		a.tg.SendMarkup(a.walletText(), a.walletMarkup())
	default:
		a.tg.Send("Perintah tidak dikenal. /help")
	}
}

// ---------------- tombol inline ----------------

func (a *admin) onCallback(cb telegram.Callback) {
	parts := strings.SplitN(cb.Data, ":", 3)
	switch parts[0] {
	case "cancel":
		a.takePending()
		a.tg.AnswerCallback(cb.ID, "Dibatalkan")
		a.tg.Edit(cb.MsgID, "Dibatalkan.", nil)

	case "sellall":
		a.tg.AnswerCallback(cb.ID, "")
		mints := a.openMints()
		for _, m := range mints {
			a.eng.ResetSellBlock(m)
			go a.eng.Close(context.WithoutCancel(a.ctx), m, "jual manual (sellall)")
		}
		a.tg.Edit(cb.MsgID, fmt.Sprintf("⏳ Menjual %d posisi", len(mints)), nil)

	case "sell":
		if len(parts) < 2 {
			return
		}
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.SendMarkup("Jual posisi "+parts[1]+" sekarang?", telegram.Inline(
			[]telegram.Btn{{Text: "✅ Ya, jual", Data: "sellok:" + parts[1]}, {Text: "✖️ Batal", Data: "cancel"}}))
	case "sellok":
		if len(parts) < 2 {
			return
		}
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.Edit(cb.MsgID, "⏳ Menjual "+parts[1], nil)
		a.sell(parts[1])

	case "cfg":
		if len(parts) < 2 {
			return
		}
		a.configCallback(cb, parts[1])
	case "stats":
		mode := ""
		if len(parts) > 1 && parts[1] != "all" {
			mode = parts[1]
		}
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.Edit(cb.MsgID, a.statsText(mode), statsMarkup())
	case "cfgmode":
		a.confirmLive(cb)
	case "stg":
		if len(parts) < 2 {
			return
		}
		a.stageCallback(cb, parts[1])
	case "cfgreset":
		if err := a.conf.Reset(); err != nil {
			a.tg.AnswerCallback(cb.ID, "Gagal: "+err.Error())
			return
		}
		a.tg.AnswerCallback(cb.ID, "Dikembalikan ke nilai .env")
		a.tg.Edit(cb.MsgID, a.configText(), a.configMarkup())

	case "w":
		if len(parts) < 2 {
			return
		}
		a.walletCallback(cb, parts[1], strings.Join(parts[2:], ""))
	default:
		a.tg.AnswerCallback(cb.ID, "")
	}
}

func (a *admin) openMints() []string {
	var mints []string
	a.st.View(func(s *store.State) {
		for m := range s.Positions {
			mints = append(mints, m)
		}
	})
	return mints
}

func (a *admin) sell(mint string) {
	a.eng.ResetSellBlock(mint)
	go a.eng.Close(context.WithoutCancel(a.ctx), mint, "jual manual")
	a.tg.Send("⏳ Menjual " + mint)
}

// ---------------- status / posisi / trades ----------------

func (a *admin) status() string {
	cfg := a.conf.Get()
	now := time.Now()
	var b strings.Builder
	a.st.View(func(s *store.State) {
		day := now.In(cfg.Timezone).Format("2006-01-02")
		fmt.Fprintf(&b, "Mode: %s | Pause: %v\nPosisi: %d/%d\nPnL realisasi hari ini: %+.4f SOL\nRugi harian (incl. floating): %.4f / %.4f SOL",
			strings.ToUpper(cfg.Mode), s.Paused, len(s.Positions), cfg.MaxOpenPositions,
			float64(s.RealizedPnLOn(day, cfg.Timezone))/1e9, risk.DailyLossSOL(s, cfg, now), cfg.DailyMaxLossSOL)
		if s.HaltDay == day {
			b.WriteString("\n⛔ Batas rugi harian tercapai, beli dihentikan sampai besok.")
		}
	})
	if w := a.wl.Active(); w != nil {
		fmt.Fprintf(&b, "\nWallet aktif: %s", w.Pub)
		if a.rpc != nil {
			if bal, err := a.rpc.GetBalance(a.ctx, w.Pub); err == nil {
				fmt.Fprintf(&b, "\nSaldo wallet: %.4f SOL", float64(bal)/1e9)
			}
		}
	} else {
		b.WriteString("\nWallet aktif: (belum ada)")
	}
	return b.String()
}

func (a *admin) positions() {
	type row struct{ line, mint, sym string }
	var rows []row
	a.st.View(func(s *store.State) {
		for _, p := range s.Positions {
			pnl := 100 * (float64(p.LastValue)/float64(p.CostLamports) - 1)
			flag := ""
			if p.SellBlocked {
				flag = " ⛔jual-gagal"
			}
			rows = append(rows, row{fmt.Sprintf("• %s %+.1f%% (%s)%s\n  %s", p.Symbol, pnl,
				time.Since(p.OpenedAt).Round(time.Minute), flag, p.Mint), p.Mint, p.Symbol})
		}
	})
	if len(rows) == 0 {
		a.tg.Send("Tidak ada posisi terbuka.")
		return
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].line < rows[j].line })
	var lines []string
	var btns [][]telegram.Btn
	for _, r := range rows {
		lines = append(lines, r.line)
		btns = append(btns, []telegram.Btn{{Text: "💸 Jual " + r.sym, Data: "sell:" + r.mint}})
	}
	a.tg.SendMarkup(strings.Join(lines, "\n"), telegram.Inline(btns...))
}

func (a *admin) trades() string {
	var lines []string
	a.st.View(func(s *store.State) {
		for i := len(s.Trades) - 1; i >= 0 && len(lines) < 10; i-- {
			t := s.Trades[i]
			lines = append(lines, fmt.Sprintf("%s [%s] %+.4f SOL – %s", t.Symbol, t.Mode, float64(t.PnLLamports)/1e9, t.Reason))
		}
	})
	if len(lines) == 0 {
		return "Belum ada trade."
	}
	return strings.Join(lines, "\n")
}

// ---------------- konfigurasi ----------------

func display(f *config.Field, c *config.Config) string {
	v := f.Get(c)
	switch {
	case f.Kind == config.KSOL:
		v += " SOL"
	case f.Kind == config.KStages && v == "":
		v = "nonaktif (pakai trending)"
	case f.Key == "FEED_INTERVAL" && v == "0s":
		v = "nonaktif"
	}
	return v
}

func (a *admin) configText() string {
	c := a.conf.Get()
	var b strings.Builder
	b.WriteString("⚙️ Konfigurasi aktif (ketuk untuk mengubah):\n\n")
	for i := range config.Editable {
		f := &config.Editable[i]
		fmt.Fprintf(&b, "%s: %s\n", f.Label, display(f, c))
	}
	b.WriteString("\nPerubahan berlaku langsung tanpa restart dan tersimpan di file settings (menimpa nilai .env).")
	return b.String()
}

func (a *admin) configMarkup() map[string]any {
	c := a.conf.Get()
	var rows [][]telegram.Btn
	var row []telegram.Btn
	for i := range config.Editable {
		f := &config.Editable[i]
		row = append(row, telegram.Btn{Text: f.Label + ": " + display(f, c), Data: "cfg:" + f.Key})
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if row != nil {
		rows = append(rows, row)
	}
	rows = append(rows, []telegram.Btn{{Text: "♻️ Reset ke nilai .env", Data: "cfg:#reset"}})
	return telegram.Inline(rows...)
}

func (a *admin) configCallback(cb telegram.Callback, key string) {
	if key == "#reset" {
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.SendMarkup("Kembalikan SEMUA konfigurasi ke nilai .env?", telegram.Inline(
			[]telegram.Btn{{Text: "✅ Ya, reset", Data: "cfgreset"}, {Text: "✖️ Batal", Data: "cancel"}}))
		return
	}
	f := config.FieldByKey(key)
	if f == nil {
		a.tg.AnswerCallback(cb.ID, "Key tidak dikenal")
		return
	}
	if key == "DRY_RUN" && a.conf.Get().Mode == "dry" {
		// Pindah ke LIVE (transaksi nyata) butuh konfirmasi.
		a.tg.AnswerCallback(cb.ID, "")
		if a.wl.Active() == nil {
			a.tg.Send("❌ Tidak bisa pindah ke LIVE: belum ada wallet aktif. Import wallet lewat menu 👛 Wallet.")
			return
		}
		a.tg.SendMarkup("⚠️ Pindah ke mode LIVE? Pembelian berikutnya memakai SOL sungguhan dari wallet aktif:\n"+a.wl.Active().Pub,
			telegram.Inline([]telegram.Btn{{Text: "✅ Ya, LIVE", Data: "cfgmode:live"}, {Text: "✖️ Batal", Data: "cancel"}}))
		return
	}
	if f.Kind == config.KStages {
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.SendMarkup(a.stageText(), a.stageMarkup())
		return
	}
	if f.Kind == config.KBool {
		next := "true"
		if f.Get(a.conf.Get()) == "true" {
			next = "false"
		}
		if err := a.conf.Set(key, next); err != nil {
			a.tg.AnswerCallback(cb.ID, "Gagal: "+err.Error())
			return
		}
		a.tg.AnswerCallback(cb.ID, f.Label+" = "+next)
		a.tg.Edit(cb.MsgID, a.configText(), a.configMarkup())
		return
	}
	a.setPending(key)
	a.tg.AnswerCallback(cb.ID, "")
	unit := map[config.Kind]string{
		config.KFloat: "angka", config.KInt: "bilangan bulat", config.KDur: "durasi (contoh 30m, 2h)", config.KSOL: "angka dalam SOL",
	}[f.Kind]
	a.tg.SendMarkup(fmt.Sprintf("Kirim nilai baru untuk %s (%s).\nSekarang: %s\nContoh: %s",
		f.Label, unit, display(f, a.conf.Get()), f.Hint), telegram.Inline(
		[]telegram.Btn{{Text: "✖️ Batal", Data: "cancel"}}))
}

func (a *admin) applyConfig(key, val string) {
	f := config.FieldByKey(key)
	if err := a.conf.Set(key, val); err != nil {
		a.setPending(key) // tetap menunggu input yang benar
		a.tg.SendMarkup("❌ "+err.Error()+"\nKirim ulang nilainya, atau batalkan.", telegram.Inline(
			[]telegram.Btn{{Text: "✖️ Batal", Data: "cancel"}}))
		return
	}
	a.tg.Send(fmt.Sprintf("✅ %s = %s", f.Label, display(f, a.conf.Get())))
	a.tg.SendMarkup(a.configText(), a.configMarkup())
}

// ---------------- wallet ----------------

func (a *admin) walletText() string {
	var b strings.Builder
	b.WriteString("👛 Wallet:\n\n")
	list := a.wl.List()
	if len(list) == 0 {
		b.WriteString("(belum ada wallet)\n")
	}
	for _, w := range list {
		mark := "▫️"
		if w.Active {
			mark = "✅"
		}
		fmt.Fprintf(&b, "%s %s\n%s", mark, w.Name, w.Pub)
		if a.rpc != nil {
			if bal, err := a.rpc.GetBalance(a.ctx, w.Pub); err == nil {
				fmt.Fprintf(&b, "\nSaldo: %.4f SOL", float64(bal)/1e9)
			}
		}
		b.WriteString("\n\n")
	}
	b.WriteString("Pembelian baru memakai wallet aktif (✅). Posisi yang sudah terbuka selalu dijual dari wallet yang membelinya.")
	return b.String()
}

func (a *admin) walletMarkup() map[string]any {
	var rows [][]telegram.Btn
	for _, w := range a.wl.List() {
		var row []telegram.Btn
		if !w.Active {
			row = append(row, telegram.Btn{Text: "✅ Aktifkan " + w.Name, Data: "w:act:" + w.Pub})
		}
		if !w.FromEnv && !w.Active {
			row = append(row, telegram.Btn{Text: "🗑 Hapus " + w.Name, Data: "w:del:" + w.Pub})
		}
		if row != nil {
			rows = append(rows, row)
		}
	}
	rows = append(rows, []telegram.Btn{{Text: "➕ Import wallet", Data: "w:import"}})
	return telegram.Inline(rows...)
}

func (a *admin) walletUsed(pub string) bool {
	used := false
	env := a.wl.EnvPub()
	a.st.View(func(s *store.State) {
		for _, p := range s.Positions {
			if p.Wallet == pub || (p.Wallet == "" && pub == env) {
				used = true
			}
		}
	})
	return used
}

func (a *admin) walletCallback(cb telegram.Callback, action, pub string) {
	switch action {
	case "act":
		if err := a.wl.SetActive(pub); err != nil {
			a.tg.AnswerCallback(cb.ID, "Gagal: "+err.Error())
			return
		}
		a.tg.AnswerCallback(cb.ID, "Wallet aktif diganti")
		a.tg.Edit(cb.MsgID, a.walletText(), a.walletMarkup())
	case "del":
		a.tg.AnswerCallback(cb.ID, "")
		a.tg.SendMarkup("Hapus wallet "+pub+" dari bot?\nPrivate key-nya akan dihapus dari server. Pastikan Anda punya cadangannya.",
			telegram.Inline([]telegram.Btn{{Text: "✅ Ya, hapus", Data: "w:delok:" + pub}, {Text: "✖️ Batal", Data: "cancel"}}))
	case "delok":
		if err := a.wl.Remove(pub, a.walletUsed(pub)); err != nil {
			a.tg.AnswerCallback(cb.ID, "Gagal: "+err.Error())
			a.tg.Edit(cb.MsgID, "❌ "+err.Error(), nil)
			return
		}
		a.tg.AnswerCallback(cb.ID, "Wallet dihapus")
		a.tg.Edit(cb.MsgID, "🗑 Wallet dihapus: "+pub, nil)
	case "import":
		a.tg.AnswerCallback(cb.ID, "")
		a.setPending(pendImport)
		a.tg.SendMarkup("Kirim dalam satu pesan:\n<nama> <private_key_base58>\n\nContoh: utama 5Kd3...\nPesan Anda akan langsung dihapus dari chat setelah diterima. Gunakan wallet khusus bot.",
			telegram.Inline([]telegram.Btn{{Text: "✖️ Batal", Data: "cancel"}}))
	default:
		a.tg.AnswerCallback(cb.ID, "")
	}
}

func (a *admin) doImport(m telegram.Message) {
	// Hapus pesan berisi private key secepatnya, apa pun hasil import-nya.
	delErr := a.tg.Delete(m.ID)
	f := strings.Fields(m.Text)
	warn := ""
	if delErr != nil {
		warn = "\n⚠️ Pesan berisi private key GAGAL dihapus otomatis, hapus manual dari chat."
	}
	if len(f) != 2 {
		a.tg.Send("❌ Format salah. Gunakan: <nama> <private_key_base58>. Buka menu Wallet untuk mencoba lagi." + warn)
		return
	}
	pub, err := a.wl.Import(f[0], f[1])
	if err != nil {
		a.tg.Send("❌ Import gagal: " + err.Error() + warn)
		return
	}
	a.tg.SendMarkup("✅ Wallet "+f[0]+" diimport: "+pub+warn+"\n\n"+a.walletText(), a.walletMarkup())
}

// ---------------- mode live ----------------

func (a *admin) confirmLive(cb telegram.Callback) {
	if a.wl.Active() == nil {
		a.tg.AnswerCallback(cb.ID, "Belum ada wallet aktif")
		return
	}
	if err := a.conf.Set("DRY_RUN", "false"); err != nil {
		a.tg.AnswerCallback(cb.ID, "Gagal")
		a.tg.Edit(cb.MsgID, "❌ "+err.Error(), nil)
		return
	}
	a.tg.AnswerCallback(cb.ID, "Mode LIVE aktif")
	a.tg.Edit(cb.MsgID, "🔴 Mode LIVE aktif. Wallet: "+a.wl.Active().Pub+"\nPosisi DRY yang masih terbuka tetap ditutup secara simulasi.", nil)
}

// ---------------- stage GMGN ----------------

func (a *admin) stageText() string {
	cur := a.conf.Get().GMGNStages
	txt := "Stage GMGN (sumber kandidat dari /v1/trenches). Ketuk untuk memilih/membatalkan.\n" +
		"Tanpa pilihan = memakai GMGN trending (perilaku lama).\n\nAktif: "
	if len(cur) == 0 {
		return txt + "nonaktif (trending)"
	}
	return txt + strings.Join(cur, ", ")
}

func (a *admin) stageMarkup() map[string]any {
	on := map[string]bool{}
	for _, s := range a.conf.Get().GMGNStages {
		on[s] = true
	}
	var rows [][]telegram.Btn
	for _, s := range config.Stages {
		mark := "▫️ "
		if on[s] {
			mark = "✅ "
		}
		rows = append(rows, []telegram.Btn{{Text: mark + s, Data: "stg:" + s}})
	}
	rows = append(rows, []telegram.Btn{{Text: "Semua", Data: "stg:#all"}, {Text: "Nonaktif (trending)", Data: "stg:#none"}})
	return telegram.Inline(rows...)
}

func (a *admin) stageCallback(cb telegram.Callback, st string) {
	cur := a.conf.Get().GMGNStages
	var next []string
	switch st {
	case "#all":
		next = config.Stages
	case "#none":
		next = nil
	default:
		found := false
		for _, s := range cur {
			if s == st {
				found = true
				continue
			}
			next = append(next, s)
		}
		if !found {
			next = append(next, st)
		}
		// Urutkan sesuai urutan baku agar tampilan konsisten.
		ordered := []string{}
		for _, s := range config.Stages {
			for _, n := range next {
				if n == s {
					ordered = append(ordered, s)
				}
			}
		}
		next = ordered
	}
	if err := a.conf.Set("GMGN_STAGES", strings.Join(next, ",")); err != nil {
		a.tg.AnswerCallback(cb.ID, "Gagal: "+err.Error())
		return
	}
	a.tg.AnswerCallback(cb.ID, "Tersimpan")
	a.tg.Edit(cb.MsgID, a.stageText(), a.stageMarkup())
}

// ---------------- statistik ----------------

func (a *admin) statsText(mode string) string {
	var txt string
	a.st.View(func(s *store.State) { txt = engine.TradeStats(s.Trades, mode) })
	return txt
}

func statsMarkup() map[string]any {
	return telegram.Inline([]telegram.Btn{
		{Text: "Semua", Data: "stats:all"}, {Text: "DRY", Data: "stats:dry"}, {Text: "LIVE", Data: "stats:live"}})
}
