// Package dexscreener: GET /tokens/v1/solana/{addresses} (maks 30 alamat per request).
package dexscreener

import (
	"context"
	"strings"
	"time"

	"memebot/internal/httpx"
)

type Pair struct {
	DexID     string `json:"dexId"`
	BaseToken struct {
		Address string `json:"address"`
		Symbol  string `json:"symbol"`
	} `json:"baseToken"`
	PriceUSD string `json:"priceUsd"`
	Volume   struct {
		M5  float64 `json:"m5"`
		H1  float64 `json:"h1"`
		H24 float64 `json:"h24"`
	} `json:"volume"`
	Liquidity *struct {
		USD float64 `json:"usd"`
	} `json:"liquidity"`
	PairCreatedAt int64 `json:"pairCreatedAt"`
}

type Stats struct {
	LiquidityUSD float64
	Volume5mUSD  float64
	Age          time.Duration
	Found        bool
}

type Client struct{ BaseURL string }

// Stats mengagregasi semua pair untuk satu token: likuiditas & volume dijumlah, umur dari pair tertua.
func (c *Client) Stats(ctx context.Context, addrs []string) (map[string]Stats, error) {
	out := map[string]Stats{}
	for i := 0; i < len(addrs); i += 30 {
		j := min(i+30, len(addrs))
		var pairs []Pair
		if err := httpx.Do(ctx, "GET", c.BaseURL+"/tokens/v1/solana/"+strings.Join(addrs[i:j], ","), nil, nil, &pairs); err != nil {
			return nil, err
		}
		for _, p := range pairs {
			s := out[p.BaseToken.Address]
			s.Found = true
			if p.Liquidity != nil {
				s.LiquidityUSD += p.Liquidity.USD
			}
			s.Volume5mUSD += p.Volume.M5
			if p.PairCreatedAt > 0 {
				age := time.Since(time.UnixMilli(p.PairCreatedAt))
				if age > s.Age {
					s.Age = age
				}
			}
			out[p.BaseToken.Address] = s
		}
	}
	return out, nil
}
