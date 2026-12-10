// Package jupiter: klien Jupiter Swap API V2 (/order + /execute).
// Docs: https://developers.jup.ag/docs/swap
package jupiter

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"memebot/internal/httpx"
)

const SOLMint = "So11111111111111111111111111111111111111112"

type Client struct {
	BaseURL string
	APIKey  string
}

type Order struct {
	RequestID      string `json:"requestId"`
	Transaction    string `json:"transaction"`
	InAmount       string `json:"inAmount"`
	OutAmount      string `json:"outAmount"`
	PriceImpactPct any    `json:"priceImpactPct"`
	FeeBps         int    `json:"feeBps"`
	Router         string `json:"router"`
	ErrorMessage   string `json:"errorMessage"`
	Error          string `json:"error"`
}

func (o *Order) OutAmountUint() (uint64, error) {
	return strconv.ParseUint(o.OutAmount, 10, 64)
}

func (c *Client) headers() map[string]string {
	if c.APIKey == "" {
		return nil
	}
	return map[string]string{"x-api-key": c.APIKey}
}

// GetOrder: taker kosong = quote saja (transaction null), dipakai untuk dry run & cek harga.
func (c *Client) GetOrder(ctx context.Context, inMint, outMint, amount, taker string, slippageBps int) (*Order, error) {
	q := url.Values{}
	q.Set("inputMint", inMint)
	q.Set("outputMint", outMint)
	q.Set("amount", amount)
	if taker != "" {
		q.Set("taker", taker)
	}
	if slippageBps > 0 {
		q.Set("slippageBps", strconv.Itoa(slippageBps))
	}
	var o Order
	if err := httpx.Do(ctx, "GET", c.BaseURL+"/order?"+q.Encode(), c.headers(), nil, &o); err != nil {
		return nil, err
	}
	if o.OutAmount == "" || o.OutAmount == "0" {
		msg := o.ErrorMessage
		if msg == "" {
			msg = o.Error
		}
		return nil, fmt.Errorf("tidak ada rute Jupiter: %s", msg)
	}
	if taker != "" && o.Transaction == "" {
		msg := o.ErrorMessage
		if msg == "" {
			msg = o.Error
		}
		return nil, fmt.Errorf("order tanpa transaksi: %s", msg)
	}
	return &o, nil
}

type ExecResult struct {
	Status    string `json:"status"`
	Signature string `json:"signature"`
	Code      int    `json:"code"`
	Error     string `json:"error"`
}

func (c *Client) Execute(ctx context.Context, signedTxB64, requestID string) (*ExecResult, error) {
	var r ExecResult
	body := map[string]string{"signedTransaction": signedTxB64, "requestId": requestID}
	if err := httpx.Do(ctx, "POST", c.BaseURL+"/execute", c.headers(), body, &r); err != nil {
		return nil, err
	}
	if r.Status != "Success" {
		return &r, errors.New("execute gagal: status=" + r.Status + " code=" + strconv.Itoa(r.Code) + " " + r.Error)
	}
	return &r, nil
}
