// Package rugcheck: GET /tokens/{mint}/report/summary dari api.rugcheck.xyz.
package rugcheck

import (
	"context"
	"encoding/json"
	"strings"

	"memebot/internal/httpx"
)

type Risk struct {
	Name  string `json:"name"`
	Level string `json:"level"`
}

type Summary struct {
	Score           float64 `json:"score"`
	ScoreNormalised float64 `json:"score_normalised"`
	Risks           []Risk  `json:"risks"`
}

type Client struct{ BaseURL string }

func (c *Client) Summary(ctx context.Context, mint string) (*Summary, error) {
	var s Summary
	err := httpx.Do(ctx, "GET", c.BaseURL+"/tokens/"+mint+"/report/summary", nil, nil, &s)
	return &s, err
}

func (s *Summary) DangerRisks() []string {
	var out []string
	for _, r := range s.Risks {
		if strings.EqualFold(r.Level, "danger") {
			out = append(out, r.Name)
		}
	}
	return out
}

// ---- Laporan lengkap: GET /tokens/{mint}/report ----

type Holder struct {
	Address string  `json:"address"`
	Owner   string  `json:"owner"`
	Pct     float64 `json:"pct"` // persen (0–100)
	Insider bool    `json:"insider"`
}

type Report struct {
	Score                 float64  `json:"score"`
	ScoreNormalised       float64  `json:"score_normalised"`
	Risks                 []Risk   `json:"risks"`
	TopHolders            []Holder `json:"topHolders"`
	GraphInsidersDetected *int     `json:"graphInsidersDetected"`
	Markets               []struct {
		LP *struct {
			LPLockedPct float64 `json:"lpLockedPct"`
		} `json:"lp"`
	} `json:"markets"`

	// Ketersediaan authority dibedakan antara null (disabled) dan field tidak ada (tidak diketahui).
	MintKnown, FreezeKnown     bool
	MintEnabled, FreezeEnabled bool
}

func (c *Client) Report(ctx context.Context, mint string) (*Report, error) {
	var raw json.RawMessage
	if err := httpx.Do(ctx, "GET", c.BaseURL+"/tokens/"+mint+"/report", nil, nil, &raw); err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	// mintAuthority/freezeAuthority ada di top-level dan di objek "token".
	var shape struct {
		Mint   json.RawMessage `json:"mintAuthority"`
		Freeze json.RawMessage `json:"freezeAuthority"`
		Token  struct {
			Mint   json.RawMessage `json:"mintAuthority"`
			Freeze json.RawMessage `json:"freezeAuthority"`
		} `json:"token"`
	}
	_ = json.Unmarshal(raw, &shape)
	r.MintKnown, r.MintEnabled = authority(shape.Mint, shape.Token.Mint)
	r.FreezeKnown, r.FreezeEnabled = authority(shape.Freeze, shape.Token.Freeze)
	return &r, nil
}

// authority: known=false bila field tidak ada di kedua lokasi; enabled=true bila berisi alamat.
func authority(vals ...json.RawMessage) (known, enabled bool) {
	for _, v := range vals {
		if len(v) == 0 {
			continue
		}
		known = true
		var s *string
		if json.Unmarshal(v, &s) == nil && s != nil && *s != "" {
			return true, true
		}
	}
	return known, false
}

// Top10Pct menjumlah pct 10 holder teratas; ok=false bila data holder kosong.
func (r *Report) Top10Pct() (float64, bool) {
	if len(r.TopHolders) == 0 {
		return 0, false
	}
	sum := 0.0
	for i, h := range r.TopHolders {
		if i == 10 {
			break
		}
		sum += h.Pct
	}
	return sum, true
}

// LPLockedPct mengambil nilai terbesar di antara market; ok=false bila tidak ada data LP.
func (r *Report) LPLockedPct() (float64, bool) {
	best, ok := 0.0, false
	for _, m := range r.Markets {
		if m.LP != nil {
			ok = true
			if m.LP.LPLockedPct > best {
				best = m.LP.LPLockedPct
			}
		}
	}
	return best, ok
}

func (r *Report) DangerRisks() []string {
	return (&Summary{Risks: r.Risks}).DangerRisks()
}
