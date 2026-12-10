// Package rugcheck: GET /tokens/{mint}/report/summary dari api.rugcheck.xyz.
package rugcheck

import (
	"context"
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
