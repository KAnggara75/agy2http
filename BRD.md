# Business Requirements Document (BRD)
**Nama Proyek:** `agy2http` (Antigravity CLI to HTTP API Bridge)  
**Versi:** 1.0  
**Tanggal:** 8 Desember 2026  
**Status:** Approved for Development  

---

## 1. Latar Belakang & Pernyataan Masalah

### 1.1 Konteks
Saat ini, interaksi dengan Google Antigravity (`agy` CLI) dilakukan secara manual melalui terminal interaktif pada node host (`vivo`). Sementara itu, ekosistem otomasi dan AI agent lainnya (seperti Hermes Agent, n8n, dan layanan internal di cluster Kubernetes K3s) berjalan secara terdistribusi dan membutuhkan antarmuka HTTP/REST standar untuk mendelegasikan tugas berbasis LLM/agent.

### 1.2 Permasalahan Utama
1. **Tidak Ada Antarmuka Jaringan:** `agy` CLI hanya dapat diakses melalui terminal lokal (`stdin`/`stdout`), sehingga tidak bisa dipanggil oleh microservice di cluster K3s maupun client eksternal.
2. **Kendala Autentikasi OAuth pada Container:** `agy` CLI menggunakan alur autentikasi berbasis OAuth browser dengan rotasi *refresh token* stateful di penyimpanan lokal host. Memaksakan `agy` berjalan di dalam stateless Kubernetes Pod berisiko menyebabkan kegagalan autentikasi (`401 Unauthorized` / *invalid_grant*) dan korupsi file sesi jika menggunakan network storage seperti NFS.
3. **Risiko Keamanan & Stabilitas Eksekusi:** Mengekspos CLI agentic secara langsung tanpa pembatasan konkurensi, isolasi direktori kerja, dan kontrol akses berisiko menyebabkan *resource exhaustion* (CPU/RAM habis akibat proses paralel berlebih) serta *Remote Code Execution (RCE)* tidak terkendali pada node `vivo`.

---

## 2. Tujuan Proyek (Objectives)

1. **Menyediakan HTTP API Bridge:** Membungkus eksekusi headless `agy -p` menjadi RESTful HTTP API menggunakan bahasa Go (`agy2http`) tanpa ketergantungan library eksternal yang kompleks.
2. **Mempertahankan Keandalan OAuth:** Menjalankan layanan secara native sebagai `systemd` service di host `vivo` agar mekanisme login dan rotasi token OAuth `agy` berjalan stabil tanpa terganggu siklus hidup container.
3. **Mendukung Kontinuitas Percakapan (Stateful Session):** Memanfaatkan `conversation_id` bawaan `agy` CLI untuk mempertahankan konteks percakapan antar-request serta mengoptimalkan efisiensi token melalui *prompt caching*.
4. **Konektivitas Aman (Internal & Eksternal):** Menyediakan akses privat ke cluster K3s melalui jaringan Tailscale, serta opsi eksposur publik yang terproteksi melalui Cloudflare Tunnel dan Cloudflare Zero Trust.

---

## 3. Ruang Lingkup (Scope)

### 3.1 In-Scope (Termasuk dalam Lingkup)
* Pengembangan HTTP server ringan berbasis Go (`net/http` + `os/exec`) dengan nama binary `agy2http`.
* Endpoint eksekusi prompt non-interaktif (`POST /v1/prompt`) dan health check (`GET /healthz`).
* Manajemen sesi menggunakan `conversation_id` dengan proteksi *concurrency lock* per sesi.
* Pembatasan jumlah eksekusi paralel (*global worker semaphore*) dan batas waktu eksekusi (*execution timeout*).
* Isolasi direktori kerja (*sandbox workspace*) untuk mencegah akses tidak sah ke file sistem sensitif di host `vivo`.
* Konfigurasi `systemd` service di node `vivo`, konfigurasi Kubernetes `Service`/`Endpoints` untuk K3s, serta panduan integrasi Cloudflare Tunnel.

### 3.2 Out-of-Scope (Di Luar Lingkup)
* Pembuatan antarmuka pengguna grafis (Web UI / Dashboard).
* Pengelolaan atau penyimpanan riwayat chat jangka panjang di database eksternal (PostgreSQL/Redis).
* Otomatisasi alur login browser OAuth secara headless (proses login awal tetap dilakukan manual oleh administrator di host `vivo`).
* Multi-node active-active clustering untuk binary `agy` (arsitektur dikunci pada single-host execution di `vivo`).

---

## 4. Pemangku Kepentingan & Pengguna (Stakeholders & Users)

| Peran | Deskripsi | Kebutuhan Utama |
| :--- | :--- | :--- |
| **System / Platform Owner** | Administrator infrastruktur `vivo` dan cluster K3s. | Deployment mudah (`systemd` + single binary), logging terstruktur, dan keamanan host terjaga. |
| **Internal AI Services (K3s Pods)** | Layanan seperti Hermes Agent atau workflow automation di K3s (`kvm2`/`kvm4`). | Endpoint HTTP internal yang stabil (`agy2http.ai.svc.cluster.local`) dengan respons JSON terstruktur. |
| **External API Consumers** | Client atau webhook di luar jaringan lokal/Tailnet (via Cloudflare). | Endpoint HTTPS publik yang aman, terautentikasi, dan memiliki penanganan timeout yang jelas. |

---

## 5. Kebutuhan Tingkat Tinggi (High-Level Requirements)

1. **HLR-01 (Headless Execution):** Sistem harus mengeksekusi `agy` dalam mode cetak non-interaktif (`-p`) dengan format keluaran JSON (`--output-format json`).
2. **HLR-02 (Session Continuity):** Sistem harus mengembalikan `conversation_id` pada setiap respons sukses dan mengizinkan client mengirimkan kembali ID tersebut untuk melanjutkan konteks percakapan.
3. **HLR-03 (Concurrency & Stability):** Sistem harus mencegah *race condition* pada file sesi yang sama dan membatasi jumlah proses `agy` yang berjalan bersamaan di host.
4. **HLR-04 (Security & Sandboxing):** Sistem harus menolak request tanpa kredensial yang valid (`Bearer Token` / Cloudflare Access) dan membatasi eksekusi `agy` hanya di dalam direktori sandbox yang ditentukan.
5. **HLR-05 (Observability & Health Monitoring):** Sistem harus menyediakan endpoint `/healthz` dan mendeteksi kegagalan autentikasi OAuth agar administrator segera mendapat sinyal jika sesi login perlu diperbarui.

---

## 6. Kriteria Keberhasilan (Success Metrics)

* **Fungsionalitas:** Client dari dalam Pod K3s maupun via Cloudflare Tunnel berhasil mengirim prompt dan menerima respons JSON valid dari `agy` dengan `conversation_id` yang persisten.
* **Stabilitas OAuth:** Layanan berjalan terus-menerus di `vivo` tanpa kegagalan *token refresh* selama sesi OAuth Google aktif.
* **Keamanan:** Tidak ada port `agy2http` yang terbuka langsung ke IP publik tanpa melalui Tailscale atau Cloudflare Tunnel + Zero Trust; percobaan *directory traversal* pada parameter workspace ditolak (`HTTP 400`).
* **Resiliensi Beban:** Pengiriman 10 request bersamaan tidak menyebabkan *crash* atau *out-of-memory* (OOM) pada host `vivo` berkat mekanisme antrean dan pembatasan konkurensi.