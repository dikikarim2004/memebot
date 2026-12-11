package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"memebot/internal/config"
	"memebot/internal/gmgn"
	"memebot/internal/jupiter"
	"memebot/internal/rugcheck"
	"memebot/internal/store"
)

type fake struct {
	rug     string
	outBuy  string
	outSell string
}

func (f *fake) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/report"):
			w.Write([]byte(f.rug))
		case r.URL.Path == "/v1/token/security":
			w.Write([]byte(`{"code":0,"data":{"renounced_mint":true}}`))
		case r.URL.Path == "/order":
			out := f.outSell
			if r.URL.Query().Get("inputMint") == jupiter.SOLMint {
				out = f.outBuy
			}
			w.Write([]byte(`{"requestId":"x","outAmount":"` + out + `"}`))
		default:
			w.WriteHeader(404)
		}
	}))
}

func newEngine(t *testing.T, srvURL string, mod func(c *config.Config)) (*Engine, *[]string) {
	c := &config.Config{Mode: "dry", SOLPerPositionLamports: 1_000_000, MaxOpenPositions: 3, TakeProfitPct: 3, StopLossPct: 25,
		MaxHoldDuration: time.Hour, DailyMaxLossSOL: 0.01, MinAgeMinutes: 10, MaxAgeMinutes: 180, MaxRugcheckScore: 21,
		RejectDangerRisk: true, RequireGMGNSec: true, MaxRoundTripLoss: 10, RequireMintDisabled: true,
		RequireFreezeDisabled: true, StopLossEnabled: true, MaxTop10HolderPct: 15, MinLPLockedPct: 0, MaxInsiders: 0, Timezone: time.UTC}
	if mod != nil {
		mod(c)
	}
	h, err := config.NewHolder(c, filepath.Join(t.TempDir(), "s.json"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := store.Open(filepath.Join(t.TempDir(), "st.json"))
	jup := &jupiter.Client{BaseURL: srvURL}
	var mu sync.Mutex
	msgs := []string{}
	e := &Engine{Conf: h, Store: st, Jup: jup, Dry: &DryExecutor{Jup: jup},
		GMGN: &gmgn.Client{BaseURL: srvURL, APIKey: "k"}, Rug: &rugcheck.Client{BaseURL: srvURL},
		Notify: func(s string) { mu.Lock(); msgs = append(msgs, s); mu.Unlock() }}
	return e, &msgs
}

func TestVetBlocksLikeExample(t *testing.T) {
	f := &fake{rug: `{"mintAuthority":null,"freezeAuthority":null,"topHolders":[{"pct":15},{"pct":10}],"markets":[{"lp":{"lpLockedPct":100}}],"graphInsidersDetected":0,"score_normalised":1}`,
		outBuy: "5000", outSell: "990000"}
	srv := f.server()
	defer srv.Close()
	e, _ := newEngine(t, srv.URL, nil)
	d, ok := e.vet(context.Background(), "M")
	if ok {
		t.Fatal("harus BLOCKED karena top10 25% > 15%")
	}
	for _, want := range []string{"FAIL: ", "mint authority disabled", "freeze authority disabled", "Top 10 25.00%", "LP locked 100.00%", "insiders 0", "top-10 holders own 25.00% (maximum 15%)", "source=RugCheck public API", "checkedAt="} {
		if !strings.Contains(d, want) {
			t.Fatalf("detail tidak memuat %q:\n%s", want, d)
		}
	}
}

func TestVetPassAndUnknownFailClosed(t *testing.T) {
	f := &fake{rug: `{"mintAuthority":null,"freezeAuthority":null,"topHolders":[{"pct":5}],"markets":[],"graphInsidersDetected":0,"score_normalised":1}`,
		outBuy: "5000", outSell: "960000"}
	srv := f.server()
	defer srv.Close()
	e, _ := newEngine(t, srv.URL, nil)
	if d, ok := e.vet(context.Background(), "M"); !ok || !strings.HasPrefix(d, "PASS: ") || !strings.Contains(d, "round-trip 4.0%") {
		t.Fatalf("harus PASS: %s", d)
	}
	// LP diwajibkan tapi data LP tidak ada -> tolak (fail-closed)
	e.Conf.Set("MIN_LP_LOCKED_PCT", "50")
	if d, ok := e.vet(context.Background(), "M"); ok || !strings.Contains(d, "data LP tidak tersedia") {
		t.Fatalf("harus FAIL: %s", d)
	}
	// authority tidak diketahui -> tolak
	f.rug = `{"topHolders":[{"pct":5}],"graphInsidersDetected":0}`
	e.Conf.Set("MIN_LP_LOCKED_PCT", "0")
	if d, ok := e.vet(context.Background(), "M"); ok || !strings.Contains(d, "mint authority unknown") {
		t.Fatalf("harus FAIL: %s", d)
	}
}

// Reproduksi kasus nyata: swap 0.001 SOL, total keluar 0.0033 SOL (rent token account + fee),
// nilai jual 0.00096 SOL. Versi lama menghitung -71% dan langsung stop loss.
func TestStopLossUsesSwapBasis(t *testing.T) {
	f := &fake{outSell: "960000"}
	srv := f.server()
	defer srv.Close()
	e, msgs := newEngine(t, srv.URL, nil)
	e.Store.Update(func(s *store.State) {
		s.Positions["M"] = &store.Position{Mint: "M", Symbol: "SC", Mode: "dry", CostLamports: 3_300_000,
			SwapLamports: 1_000_000, TokenAmount: "5000", OpenedAt: time.Now()}
	})
	e.monitor(context.Background())
	var open bool
	e.Store.View(func(s *store.State) { open = s.Positions["M"] != nil })
	if !open || len(*msgs) != 0 {
		t.Fatalf("posisi -4%% tidak boleh kena stop loss 25%%: %v", *msgs)
	}
	// harga turun 30% dari basis swap -> stop loss
	f.outSell = "700000"
	e.monitor(context.Background())
	e.Store.View(func(s *store.State) { open = s.Positions["M"] != nil })
	if open || len(*msgs) != 1 || !strings.Contains((*msgs)[0], "stop loss -30.0%") {
		t.Fatalf("harus stop loss: %v", *msgs)
	}
	// take profit 3%
	e.Store.Update(func(s *store.State) {
		s.Positions["N"] = &store.Position{Mint: "N", Symbol: "X", Mode: "dry", CostLamports: 3_300_000,
			SwapLamports: 1_000_000, TokenAmount: "5000", OpenedAt: time.Now()}
	})
	f.outSell = "1040000"
	e.monitor(context.Background())
	if !strings.Contains((*msgs)[1], "take profit 4.0%") {
		t.Fatalf("harus take profit: %v", (*msgs)[1])
	}
}

func TestFeedNonBlockingDigest(t *testing.T) {
	e, msgs := newEngine(t, "http://127.0.0.1:1", func(c *config.Config) { c.FeedInterval = time.Minute })
	e.feedNote(func(f *feedStats) {
		f.scans = 3
		f.addItem(gmgn.Token{Symbol: "Pablo", Address: "8BFk", Stage: "completed"}, dexStats(), "FAIL: x", false)
	})
	e.maybeFeed() // interval belum lewat
	if len(*msgs) != 0 {
		t.Fatal("feed terlalu cepat")
	}
	e.lastFeed = time.Now().Add(-2 * time.Minute)
	e.maybeFeed()
	if len(*msgs) != 1 || !strings.Contains((*msgs)[0], "❌ BLOCKED Pablo [completed]") || !strings.Contains((*msgs)[0], "Scan: 3") {
		t.Fatalf("feed salah: %v", *msgs)
	}
}

func TestStopLossDisabled(t *testing.T) {
	f := &fake{outSell: "500000"} // -50% dari basis
	srv := f.server()
	defer srv.Close()
	e, msgs := newEngine(t, srv.URL, func(c *config.Config) { c.StopLossEnabled = false })
	e.Store.Update(func(s *store.State) {
		s.Positions["M"] = &store.Position{Mint: "M", Symbol: "SC", Mode: "dry", CostLamports: 3_300_000,
			SwapLamports: 1_000_000, TokenAmount: "5000", OpenedAt: time.Now()}
	})
	e.monitor(context.Background())
	var open bool
	e.Store.View(func(s *store.State) { open = s.Positions["M"] != nil })
	if !open || len(*msgs) != 0 {
		t.Fatalf("SL nonaktif: posisi -50%% tidak boleh dijual: %v", *msgs)
	}
	f.outSell = "1040000" // take profit tetap jalan
	e.monitor(context.Background())
	if len(*msgs) != 1 || !strings.Contains((*msgs)[0], "take profit") {
		t.Fatalf("TP harus tetap jalan: %v", *msgs)
	}
	// diaktifkan lagi lewat Telegram -> SL berlaku
	e.Conf.Set("STOP_LOSS_ENABLED", "true")
	e.Store.Update(func(s *store.State) {
		s.Positions["N"] = &store.Position{Mint: "N", Symbol: "X", Mode: "dry", CostLamports: 1_000_000,
			SwapLamports: 1_000_000, TokenAmount: "5000", OpenedAt: time.Now()}
	})
	f.outSell = "500000"
	e.monitor(context.Background())
	if len(*msgs) != 2 || !strings.Contains((*msgs)[1], "stop loss -50.0%") {
		t.Fatalf("SL aktif harus menjual: %v", *msgs)
	}
}

func TestTradeStats(t *testing.T) {
	tr := []store.Trade{
		{Mode: "dry", SwapIn: 1, PricePct: 10, EntryAgeMin: 12, Stage: "completed", PeakPct: 15, TroughPct: -2, PnLLamports: 1e6},
		{Mode: "dry", SwapIn: 1, PricePct: -20, EntryAgeMin: 45, Stage: "completed", PeakPct: 1, TroughPct: -25, PnLLamports: -2e6},
		{Mode: "live", SwapIn: 1, PricePct: 5, EntryAgeMin: 200, PnLLamports: 0},
		{Mode: "dry", PnLLamports: 5}, // lama
	}
	s := TradeStats(tr, "dry")
	for _, w := range []string{"Semua: 2 trade | win 50%", "<15m: 1 trade | win 100% | rata² harga +10.0%", "30–60m: 1 trade | win 0%", "completed: 2 trade", "(1 trade lama", "≥3j: -"} {
		if !strings.Contains(s, w) {
			t.Fatalf("tidak memuat %q:\n%s", w, s)
		}
	}
	if !strings.Contains(TradeStats(tr, ""), "trending: 1 trade") {
		t.Fatal("stage kosong harus = trending")
	}
}

type fakeLive struct{ refund uint64 }

func (f *fakeLive) Name() string { return "live" }
func (f *fakeLive) Buy(context.Context, string, uint64) (string, uint64, string, string, error) {
	return "", 0, "", "", nil
}
func (f *fakeLive) Sell(context.Context, string, string, string) (uint64, string, error) {
	return 960_000, "SELL", nil
}
func (f *fakeLive) CloseEmpty(context.Context, string, string) (uint64, string, error) {
	return f.refund, "CLOSE", nil
}

func TestCloseRefundsRentIntoPnL(t *testing.T) {
	e, msgs := newEngine(t, "http://127.0.0.1:1", func(c *config.Config) { c.CloseTokenAccount = true })
	e.Live = &fakeLive{refund: 2_039_280}
	e.Store.Update(func(s *store.State) {
		s.Positions["M"] = &store.Position{Mint: "M", Symbol: "SC", Mode: "live", CostLamports: 3_300_000,
			SwapLamports: 1_000_000, TokenAmount: "1", OpenedAt: time.Now(), EntryAgeMin: 12, Stage: "completed", PeakPct: 7}
	})
	if err := e.Close(context.Background(), "M", "take profit"); err != nil {
		t.Fatal(err)
	}
	var tr store.Trade
	e.Store.View(func(s *store.State) { tr = s.Trades[0] })
	// 960000 + 2039280 - 3300000 = -300720
	if tr.PnLLamports != -300_720 || tr.RentRefund != 2_039_280 || tr.CloseSig != "CLOSE" || tr.EntryAgeMin != 12 || tr.PeakPct != 7 || tr.SwapIn != 1_000_000 {
		t.Fatalf("trade salah: %+v", tr)
	}
	if len(*msgs) != 2 || !strings.Contains((*msgs)[1], "rent kembali +0.0020 SOL") {
		t.Fatalf("notifikasi: %v", *msgs)
	}
	// toggle off -> tidak menutup
	e.Conf.Set("CLOSE_TOKEN_ACCOUNT", "false")
	e.Store.Update(func(s *store.State) {
		s.Positions["N"] = &store.Position{Mint: "N", Mode: "live", CostLamports: 1, SwapLamports: 1, OpenedAt: time.Now()}
	})
	e.Close(context.Background(), "N", "x")
	if len(*msgs) != 3 {
		t.Fatalf("tidak boleh ada notifikasi close: %v", *msgs)
	}
}
