# memebot — Bot Trading Memecoin Solana via Telegram (Go)

Ditulis dengan **standard library Go saja** (tanpa dependensi pihak ketiga). Butuh Go ≥ 1.22.

## Alur kerja
1. **Scanner** (`SCAN_INTERVAL`): ambil token trending SOL dari GMGN `GET /v1/market/rank`.
2. **Filter murah**: DexScreener `/tokens/v1/solana/{mint}` → likuiditas, volume 5 menit, umur pair.
3. **Filter keamanan**: RugCheck `/tokens/{mint}/report/summary` (skor & risiko level *danger*), GMGN `GET /v1/token/security` (fail-closed).
4. **Simulasi round-trip** Jupiter: quote SOL→token lalu token→SOL. Token yang tidak bisa dijual atau rugi round-trip besar ditolak.
5. **Risk manager**: pause, slot posisi, batas rugi harian (realisasi + floating), saldo minimum.
6. **Eksekusi** Jupiter Swap API V2: `/order` (+`taker`) → tanda tangan lokal (ed25519) → `/execute`.
7. **Monitor** (`MONITOR_INTERVAL`): nilai jual riil tiap posisi via `/order` tanpa taker → TP / SL / timeout → jual otomatis. Jual gagal di-retry dengan quote baru; setelah 5x gagal auto-sell dihentikan untuk posisi itu dan Anda diberi tahu.

**Dry run** memakai alur yang sama persis; hanya eksekusinya berupa quote Jupiter (fee & price impact sudah termasuk), tanpa transaksi.

## Kontrol lewat Telegram
Tombol menetap di footer chat: **Status, Posisi, Trades, Pause, Resume, Jual Semua, Konfigurasi, Wallet, Bantuan**. Perintah teks tetap berfungsi: `/status` `/positions` `/trades` `/pause` `/resume` `/sell <mint>` `/sellall` `/config` `/wallet` `/cancel` `/help`.

**⚙️ Konfigurasi**: 15 parameter filter & risiko (MIN_LIQUIDITY_USD … MIN_SOL_RESERVE) bisa diubah langsung, berlaku tanpa restart. Nilai divalidasi dengan aturan yang sama seperti saat start. Perubahan disimpan di `data/settings.json` dan menimpa nilai `.env`. Tombol **Reset ke nilai .env** menghapus semua override.

**Dry run ↔ live** bisa dipindah dari menu Konfigurasi (pindah ke LIVE meminta konfirmasi dan butuh wallet aktif + `SOLANA_RPC_URL`). Posisi terbuka selalu ditutup dengan mode saat dibeli.

**Filter anti-rug** (RugCheck laporan lengkap): mint authority, freeze authority, top 10 holder %, LP locked %, insiders (`graphInsidersDetected`), skor, risiko danger. Data yang tidak tersedia = gagal bila filter aktif. Catatan: top 10 dijumlah langsung dari `topHolders` RugCheck, sehingga bisa ikut menghitung akun pool/bonding curve.

**Stage GMGN**: pilih `new_creation` / `near_completion` / `completed` (satu, beberapa, atau semua). Bila dipilih, kandidat diambil dari `POST /v1/trenches` (format body sesuai gmgn-cli resmi); bila kosong, dari trending seperti sebelumnya.

**Feed screening**: ringkasan tiap `FEED_INTERVAL` berisi jumlah token per tahap, alasan gugur di DexScreener, dan detail anti-rug token yang dicek (PASS/BLOCKED). Semua pesan Telegram dikirim lewat antrian di goroutine terpisah sehingga tidak menahan screening maupun swap.

**TP/SL** dihitung dari jumlah SOL yang di-swap, bukan dari total SOL keluar (yang ikut memuat rent token account ±0,00204 SOL dan fee). PnL bersih tetap ditampilkan di notifikasi jual.

**Top 10 holder** dihitung *ex-pool*: holder yang tercatat di `knownAccounts` RugCheck bertipe `AMM`/`LOCKER`, serta akun market (pubkey, liquidityA/BAccount), tidak dihitung sebagai whale.

**Tutup token account** (`CLOSE_TOKEN_ACCOUNT`, live): setelah jual, token account yang saldonya 0 ditutup (instruksi SPL `CloseAccount`, Token & Token-2022) sehingga rent kembali ke wallet; refund ditambahkan ke PnL bersih. Proses ini berjalan setelah swap jual selesai & notifikasinya terkirim, tetapi transaksi berikutnya menunggu sampai close selesai (umumnya beberapa detik, maks ±15 detik) agar perhitungan saldo tidak tercampur.

**📐 Statistik** (`/stats`): win rate, rata-rata PnL harga, puncak & titik terendah selama hold, dan PnL bersih, dikelompokkan per umur token saat entry dan per stage. Data dicatat untuk trade baru (dry & live).

**👛 Wallet**: import wallet dengan format `<nama> <private_key_base58>`. Pesan berisi private key langsung dihapus dari chat. Key disimpan terenkripsi AES-256-GCM di `data/wallets.json` dengan kunci dari `WALLET_ENC_KEY`. Wallet dari `WALLET_PRIVATE_KEY` (jika ada) tampil sebagai `env` dan tidak bisa dihapus dari Telegram.
- Pembelian baru memakai wallet aktif.
- Posisi terbuka selalu dijual dari wallet yang membelinya (posisi lama sebelum update ini = wallet `env`).
- Wallet aktif atau yang masih punya posisi terbuka tidak bisa dihapus.

## Deploy di VPS
```bash
make test && make build
sudo useradd -r -s /usr/sbin/nologin memebot
sudo mkdir -p /opt/memebot/data && sudo cp memebot /opt/memebot/
sudo cp .env.example /opt/memebot/.env   # lalu isi
sudo chown -R memebot:memebot /opt/memebot && sudo chmod 600 /opt/memebot/.env
sudo cp deploy/memebot.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now memebot
journalctl -u memebot -f
```
Untuk fitur import wallet, tambahkan `WALLET_ENC_KEY` di `.env` (contoh membuat: `openssl rand -base64 32`).

Pastikan juga: **IP VPS terdaftar di whitelist API key GMGN**, dan jam VPS sinkron (`timedatectl set-ntp true`) karena GMGN menolak timestamp di luar ±5 detik.

## WAJIB diverifikasi sebelum MODE=live
Bagian-bagian ini dibuat dari dokumentasi publik tetapi **belum diuji terhadap API sungguhan**:
- **GMGN**: struktur JSON respons `/v1/market/rank` dan `/v1/token/security`. Parser mengambil semua objek yang punya field `address`. Nama parameter filter (untuk `GMGN_RANK_EXTRA_QUERY`) harus dicocokkan dengan docs di akun Anda.
- **Jupiter V2**: nama field `transaction`, `requestId`, `outAmount` pada `/order`, serta `signedTransaction`, `requestId`, `status` pada `/execute`.
- **Rute token bonding-curve pump.fun** di Jupiter: bot otomatis menolak token yang tidak punya rute jual, tapi pastikan perilakunya sesuai harapan Anda.
- **Output SOL saat jual**: hasil jual dihitung dari selisih saldo SOL native. Jika Jupiter mengembalikan wSOL (bukan SOL native), angka PnL akan salah.

Cara uji: jalankan `MODE=dry` minimal beberapa hari, pantau log (`journalctl`) dan notifikasi Telegram. Setelah itu baru `MODE=live` dengan `SOL_PER_POSITION` kecil.

## Catatan risiko
- Bot **tidak menjamin profit**. Filter hanya mengurangi risiko rug, tidak menghilangkannya.
- Fee Jupiter untuk token berumur < 24 jam lebih tinggi; ini sudah tercermin di quote dan simulasi round-trip.
- Saat bot mati, posisi **tidak** dijual. Systemd me-restart otomatis dan state dimuat ulang dari `data/state.json`.
- Gunakan wallet khusus bot berisi modal trading saja.
