package solana

import (
	"context"
	"errors"
	"math/big"

	"memebot/internal/httpx"
)

type RPC struct{ URL string }

type rpcResp[T any] struct {
	Result T `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func call[T any](ctx context.Context, url, method string, params []any) (T, error) {
	var r rpcResp[T]
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
	if err := httpx.Do(ctx, "POST", url, nil, body, &r); err != nil {
		return r.Result, err
	}
	if r.Error != nil {
		return r.Result, errors.New("rpc: " + r.Error.Message)
	}
	return r.Result, nil
}

// GetBalance mengembalikan saldo SOL native dalam lamports.
func (c *RPC) GetBalance(ctx context.Context, owner string) (uint64, error) {
	r, err := call[struct {
		Value uint64 `json:"value"`
	}](ctx, c.URL, "getBalance", []any{owner, map[string]string{"commitment": "confirmed"}})
	return r.Value, err
}

// GetTokenBalance menjumlahkan saldo semua token account milik owner untuk mint tertentu (raw amount).
func (c *RPC) GetTokenBalance(ctx context.Context, owner, mint string) (*big.Int, error) {
	type acc struct {
		Account struct {
			Data struct {
				Parsed struct {
					Info struct {
						TokenAmount struct {
							Amount string `json:"amount"`
						} `json:"tokenAmount"`
					} `json:"info"`
				} `json:"parsed"`
			} `json:"data"`
		} `json:"account"`
	}
	r, err := call[struct {
		Value []acc `json:"value"`
	}](ctx, c.URL, "getTokenAccountsByOwner", []any{
		owner, map[string]string{"mint": mint},
		map[string]string{"encoding": "jsonParsed", "commitment": "confirmed"},
	})
	if err != nil {
		return nil, err
	}
	total := new(big.Int)
	for _, a := range r.Value {
		v, ok := new(big.Int).SetString(a.Account.Data.Parsed.Info.TokenAmount.Amount, 10)
		if ok {
			total.Add(total, v)
		}
	}
	return total, nil
}
