package rugcheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func serve(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
}

func TestReportParsing(t *testing.T) {
	cases := []struct {
		name                        string
		body                        string
		mintKnown, mintOn, frzKnown bool
		frzOn                       bool
		top                         float64
		topOK                       bool
		lp                          float64
		lpOK                        bool
	}{
		{"disabled null", `{"mintAuthority":null,"freezeAuthority":null,"topHolders":[{"pct":10},{"pct":15}],"markets":[{"lp":{"lpLockedPct":100}}],"graphInsidersDetected":0,"score_normalised":1}`,
			true, false, true, false, 25, true, 100, true},
		{"enabled", `{"mintAuthority":"Abc","freezeAuthority":"Def","topHolders":[],"markets":[]}`,
			true, true, true, true, 0, false, 0, false},
		{"only in token obj", `{"token":{"mintAuthority":null,"freezeAuthority":"X"}}`,
			true, false, true, true, 0, false, 0, false},
		{"missing", `{"score":5}`, false, false, false, false, 0, false, 0, false},
	}
	for _, c := range cases {
		srv := serve(c.body)
		r, err := (&Client{BaseURL: srv.URL}).Report(context.Background(), "m")
		srv.Close()
		if err != nil {
			t.Fatal(c.name, err)
		}
		if r.MintKnown != c.mintKnown || r.MintEnabled != c.mintOn || r.FreezeKnown != c.frzKnown || r.FreezeEnabled != c.frzOn {
			t.Fatalf("%s authority salah: %+v", c.name, r)
		}
		top, ok := r.Top10Pct()
		if top != c.top || ok != c.topOK {
			t.Fatalf("%s top10 %v %v", c.name, top, ok)
		}
		lp, ok := r.LPLockedPct()
		if lp != c.lp || ok != c.lpOK {
			t.Fatalf("%s lp %v %v", c.name, lp, ok)
		}
	}
}

func TestTop10OnlyFirstTen(t *testing.T) {
	r := &Report{}
	for i := 0; i < 15; i++ {
		r.TopHolders = append(r.TopHolders, Holder{Pct: 1})
	}
	if v, _ := r.Top10Pct(); v != 10 {
		t.Fatal(v)
	}
}
