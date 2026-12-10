// Package gmgn: klien GMGN OpenAPI, normal auth (X-APIKEY + timestamp + client_id).
// Hanya endpoint baca-data; eksekusi swap memakai Jupiter.
package gmgn

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"sync"
	"time"

	"memebot/internal/httpx"
)

type Client struct {
	BaseURL string
	APIKey  string

	mu         sync.Mutex
	last       time.Time
	blockUntil time.Time
	Spacing    time.Duration
}

func uuid4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// pace menjaga jarak antar request & menghormati X-RateLimit-Reset (hindari perpanjangan ban).
func (c *Client) pace(ctx context.Context) error {
	c.mu.Lock()
	wait := time.Until(c.last.Add(c.Spacing))
	if b := time.Until(c.blockUntil); b > wait {
		wait = b
	}
	c.last = time.Now().Add(max(wait, 0))
	c.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any) (json.RawMessage, error) {
	if err := c.pace(ctx); err != nil {
		return nil, err
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	q.Set("client_id", uuid4())
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	err := httpx.Do(ctx, method, c.BaseURL+path+"?"+q.Encode(), map[string]string{"X-APIKEY": c.APIKey}, body, &env)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == 429 {
		if ts, e := strconv.ParseInt(se.Headers.Get("X-RateLimit-Reset"), 10, 64); e == nil {
			c.mu.Lock()
			c.blockUntil = time.Unix(ts, 0).Add(time.Second)
			c.mu.Unlock()
		}
	}
	if err != nil {
		return nil, err
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("gmgn code=%d msg=%s", env.Code, env.Msg)
	}
	return env.Data, nil
}

type Token struct {
	Address string
	Symbol  string
	Stage   string // diisi bila berasal dari trenches
	Raw     map[string]any
}

// collectTokens menelusuri JSON dan mengambil semua objek yang punya field "address".
// Sengaja generik karena struktur pembungkus respons bisa berbeda antar endpoint.
func collectTokens(v any, out *[]Token, seen map[string]bool) {
	switch t := v.(type) {
	case map[string]any:
		if a, ok := t["address"].(string); ok && a != "" {
			if !seen[a] {
				seen[a] = true
				s, _ := t["symbol"].(string)
				*out = append(*out, Token{Address: a, Symbol: s, Raw: t})
			}
			return
		}
		for _, x := range t {
			collectTokens(x, out, seen)
		}
	case []any:
		for _, x := range t {
			collectTokens(x, out, seen)
		}
	}
}

// TrendingSOL: GET /v1/market/rank. extraQS = query mentah tambahan (filter), cek nama param di docs.
func (c *Client) TrendingSOL(ctx context.Context, interval, extraQS string) ([]Token, error) {
	q, err := url.ParseQuery(extraQS)
	if err != nil {
		return nil, fmt.Errorf("GMGN_RANK_EXTRA_QUERY tidak valid: %w", err)
	}
	q.Set("chain", "sol")
	q.Set("interval", interval)
	data, err := c.do(ctx, "GET", "/v1/market/rank", q, nil)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	var out []Token
	collectTokens(v, &out, map[string]bool{})
	return out, nil
}

// Security: GET /v1/token/security. Dipakai sebagai gerbang fail-closed + data mentah untuk log.
func (c *Client) Security(ctx context.Context, address string) (map[string]any, error) {
	q := url.Values{}
	q.Set("chain", "sol")
	q.Set("address", address)
	data, err := c.do(ctx, "GET", "/v1/token/security", q, nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// Trenches: POST /v1/trenches?chain=sol. Format body & kunci respons mengikuti
// gmgn-cli resmi (buildTrenchesBody): {"version":"v2", "<stage>":{filters,
// launchpad_platform_v2, limit}}; respons data.new_creation, data.pump
// (= near_completion), data.completed.
func (c *Client) Trenches(ctx context.Context, stages []string) ([]Token, error) {
	body := map[string]any{"version": "v2"}
	for _, st := range stages {
		body[st] = map[string]any{
			"filters":               []string{"offchain", "onchain"},
			"launchpad_platform_v2": true,
			"limit":                 80,
		}
	}
	q := url.Values{}
	q.Set("chain", "sol")
	data, err := c.do(ctx, "POST", "/v1/trenches", q, body)
	if err != nil {
		return nil, err
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(data, &groups); err != nil {
		return nil, err
	}
	respKey := map[string]string{"new_creation": "new_creation", "near_completion": "pump", "completed": "completed"}
	var out []Token
	seen := map[string]bool{}
	for _, st := range stages {
		raw, ok := groups[respKey[st]]
		if !ok {
			continue
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("trenches %s: %w", st, err)
		}
		var toks []Token
		collectTokens(v, &toks, seen)
		for i := range toks {
			toks[i].Stage = st
		}
		out = append(out, toks...)
	}
	return out, nil
}
