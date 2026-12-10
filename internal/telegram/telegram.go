// Package telegram: notifikasi & kontrol bot via Bot API (long polling), hanya untuk chat admin.
package telegram

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"memebot/internal/httpx"
)

type Bot struct {
	Token  string
	ChatID int64
}

func (b *Bot) api(method string) string {
	return "https://api.telegram.org/bot" + b.Token + "/" + method
}

func (b *Bot) Send(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	body := map[string]any{"chat_id": b.ChatID, "text": text, "disable_web_page_preview": true}
	if err := httpx.Do(ctx, "POST", b.api("sendMessage"), nil, body, nil); err != nil {
		log.Printf("telegram send: %v", err)
	}
}

type update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		Text string `json:"text"`
	} `json:"message"`
}

// Poll membaca perintah; handler mengembalikan teks balasan.
func (b *Bot) Poll(ctx context.Context, handler func(cmd string, args []string) string) {
	var offset int64
	for ctx.Err() == nil {
		q := url.Values{}
		q.Set("timeout", "25")
		q.Set("offset", strconv.FormatInt(offset, 10))
		var r struct {
			OK     bool     `json:"ok"`
			Result []update `json:"result"`
		}
		c, cancel := context.WithTimeout(ctx, 40*time.Second)
		err := httpx.Do(c, "GET", b.api("getUpdates")+"?"+q.Encode(), nil, nil, &r)
		cancel()
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		for _, u := range r.Result {
			offset = u.UpdateID + 1
			if u.Message == nil || u.Message.Chat.ID != b.ChatID {
				continue // abaikan chat selain admin
			}
			f := strings.Fields(u.Message.Text)
			if len(f) == 0 || !strings.HasPrefix(f[0], "/") {
				continue
			}
			cmd := strings.ToLower(strings.SplitN(f[0], "@", 2)[0])
			reply := handler(cmd, f[1:])
			if reply != "" {
				b.Send(reply)
			}
		}
	}
}

func Help() string {
	return fmt.Sprint("Perintah:\n",
		"/status – mode, saldo, PnL hari ini\n",
		"/positions – posisi terbuka\n",
		"/pause – hentikan pembelian baru\n",
		"/resume – lanjutkan pembelian\n",
		"/sell <mint> – jual satu posisi sekarang\n",
		"/sellall – jual semua posisi\n",
		"/trades – 10 trade terakhir")
}
