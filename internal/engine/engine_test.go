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
