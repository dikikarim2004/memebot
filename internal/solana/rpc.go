package solana

import (
	"context"
	"errors"
	"fmt"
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

// Program ID SPL Token & Token-2022 (instruksi CloseAccount = indeks 9 di keduanya).
const (
	TokenProgram     = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	Token2022Program = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"
)

type TokenAccount struct {
	Pubkey  string
	Program string
	Amount  string
}

// GetTokenAccounts: semua token account milik owner untuk mint tertentu.
func (c *RPC) GetTokenAccounts(ctx context.Context, owner, mint string) ([]TokenAccount, error) {
	type acc struct {
		Pubkey  string `json:"pubkey"`
		Account struct {
			Owner string `json:"owner"`
			Data  struct {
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
	out := make([]TokenAccount, 0, len(r.Value))
	for _, a := range r.Value {
		out = append(out, TokenAccount{Pubkey: a.Pubkey, Program: a.Account.Owner, Amount: a.Account.Data.Parsed.Info.TokenAmount.Amount})
	}
	return out, nil
}

func (c *RPC) LatestBlockhash(ctx context.Context) (string, error) {
	r, err := call[struct {
		Value struct {
			Blockhash string `json:"blockhash"`
		} `json:"value"`
	}](ctx, c.URL, "getLatestBlockhash", []any{map[string]string{"commitment": "confirmed"}})
	return r.Value.Blockhash, err
}

func (c *RPC) SendTransaction(ctx context.Context, b64 string) (string, error) {
	return call[string](ctx, c.URL, "sendTransaction", []any{b64,
		map[string]string{"encoding": "base64", "preflightCommitment": "confirmed"}})
}

// SignatureConfirmed: (true, nil) bila confirmed/finalized; error bila transaksi gagal on-chain.
func (c *RPC) SignatureConfirmed(ctx context.Context, sig string) (bool, error) {
	r, err := call[struct {
		Value []*struct {
			ConfirmationStatus string `json:"confirmationStatus"`
			Err                any    `json:"err"`
		} `json:"value"`
	}](ctx, c.URL, "getSignatureStatuses", []any{[]string{sig}})
	if err != nil || len(r.Value) == 0 || r.Value[0] == nil {
		return false, err
	}
	if r.Value[0].Err != nil {
		return false, fmt.Errorf("transaksi gagal on-chain: %v", r.Value[0].Err)
	}
	s := r.Value[0].ConfirmationStatus
	return s == "confirmed" || s == "finalized", nil
}
