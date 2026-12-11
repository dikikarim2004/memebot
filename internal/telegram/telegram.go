// Package telegram: notifikasi & kontrol bot via Bot API (long polling), hanya untuk chat admin.
package telegram

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"memebot/internal/httpx"
)

type Bot struct {
	Token  string
	ChatID int64

	once   sync.Once
	mu     sync.Mutex
	closed bool
	queue  chan map[string]any
	done   chan struct{}
}

// worker mengirim pesan berurutan di goroutine terpisah sehingga pemanggil
// (screening, swap, monitor) tidak pernah menunggu jaringan Telegram.
func (b *Bot) start() {
	b.once.Do(func() {
		b.queue = make(chan map[string]any, 500)
		b.done = make(chan struct{})
		go func() {
			defer close(b.done)
			for body := range b.queue {
				b.call("sendMessage", body, nil)
			}
		}()
	})
}

// Close menunggu antrian terkirim (maks timeout), dipakai saat shutdown.
func (b *Bot) Close(timeout time.Duration) {
	b.start()
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.queue)
	}
	b.mu.Unlock()
	select {
	case <-b.done:
	case <-time.After(timeout):
	}
}

func (b *Bot) api(method string) string {
	return "https://api.telegram.org/bot" + b.Token + "/" + method
}

func (b *Bot) call(method string, body map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := httpx.Do(ctx, "POST", b.api(method), nil, body, out)
	if err != nil {
		log.Printf("telegram %s: %v", method, err)
	}
	return err
}

// Send dipakai untuk notifikasi engine (tanpa keyboard).
func (b *Bot) Send(text string) {
	b.SendMarkup(text, nil)
}

// SendMarkup mengirim pesan dengan reply_markup (reply keyboard footer atau inline keyboard).
// Non-blocking: pesan masuk antrian; jika antrian penuh pesan dibuang & dicatat di log.
func (b *Bot) SendMarkup(text string, markup any) {
	b.start()
	body := map[string]any{"chat_id": b.ChatID, "text": text, "disable_web_page_preview": true}
	if markup != nil {
		body["reply_markup"] = markup
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	select {
	case b.queue <- body:
	default:
		log.Printf("telegram: antrian penuh, pesan dibuang: %.80s", text)
	}
}

// Edit mengganti teks & inline keyboard pesan yang sudah ada (dipakai menu inline).
func (b *Bot) Edit(msgID int64, text string, markup any) {
	body := map[string]any{"chat_id": b.ChatID, "message_id": msgID, "text": text, "disable_web_page_preview": true}
	if markup != nil {
		body["reply_markup"] = markup
	}
	b.call("editMessageText", body, nil)
}

func (b *Bot) Delete(msgID int64) error {
	return b.call("deleteMessage", map[string]any{"chat_id": b.ChatID, "message_id": msgID}, nil)
}

func (b *Bot) AnswerCallback(id, text string) {
	b.call("answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

// ---- Markup helper ----

type Btn struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
}

func Inline(rows ...[]Btn) map[string]any {
	return map[string]any{"inline_keyboard": rows}
}

// ReplyKeyboard membuat keyboard footer yang menetap di bawah kolom chat.
func ReplyKeyboard(rows [][]string) map[string]any {
	kb := make([][]map[string]string, len(rows))
	for i, r := range rows {
		for _, t := range r {
			kb[i] = append(kb[i], map[string]string{"text": t})
		}
	}
	return map[string]any{"keyboard": kb, "resize_keyboard": true, "is_persistent": true}
}

// ---- Polling ----

type Message struct {
	ID   int64
	Text string
}

type Callback struct {
	ID    string
	Data  string
	MsgID int64
}

type update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		MessageID int64 `json:"message_id"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		Text string `json:"text"`
	} `json:"message"`
	CallbackQuery *struct {
		ID      string `json:"id"`
		Data    string `json:"data"`
		Message *struct {
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

// Poll membaca pesan teks & tombol inline dari chat admin saja.
func (b *Bot) Poll(ctx context.Context, onMsg func(Message), onCb func(Callback)) {
	var offset int64
	for ctx.Err() == nil {
		q := url.Values{}
		q.Set("timeout", "25")
		q.Set("offset", strconv.FormatInt(offset, 10))
		q.Set("allowed_updates", `["message","callback_query"]`)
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
			switch {
			case u.Message != nil && u.Message.Chat.ID == b.ChatID && strings.TrimSpace(u.Message.Text) != "":
				onMsg(Message{ID: u.Message.MessageID, Text: strings.TrimSpace(u.Message.Text)})
			case u.CallbackQuery != nil && u.CallbackQuery.Message != nil && u.CallbackQuery.Message.Chat.ID == b.ChatID:
				onCb(Callback{ID: u.CallbackQuery.ID, Data: u.CallbackQuery.Data, MsgID: u.CallbackQuery.Message.MessageID})
			}
		}
	}
}

func Help() string {
	return fmt.Sprint("Gunakan tombol di bawah, atau perintah:\n",
		"/status – mode, wallet aktif, saldo, PnL hari ini\n",
		"/positions – posisi terbuka (+ tombol jual)\n",
		"/trades – 10 trade terakhir\n",
		"/pause – hentikan pembelian baru\n",
		"/resume – lanjutkan pembelian\n",
		"/sell <mint> – jual satu posisi sekarang\n",
		"/sellall – jual semua posisi\n",
		"/config – ubah konfigurasi filter & risiko\n",
		"/wallet – kelola wallet (import, aktifkan, hapus)\n",
		"/stats [dry|live] – statistik trade per umur entry & stage\n",
		"/cancel – batalkan input yang sedang ditunggu")
}
