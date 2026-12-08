# Functional Specification Document (FSD)
**Nama Proyek:** `agy2http`  
**Versi:** 1.0  
**Tanggal:** 8 Desember 2026  
**Referensi:** `BRD.md`  

---

## 1. Arsitektur Sistem

`agy2http` beroperasi sebagai *local process bridge* di atas sistem operasi host `vivo`. Aplikasi ini menjembatani protokol HTTP/JSON dengan eksekusi child-process OS (`agy` CLI).

```text
+-------------------------------------------------------------------+
|                        External / K3s Clients                     |
|   [Hermes Agent (K3s Pod)]          [External Webhook / Client]   |
+--------------+-----------------------------------+----------------+
               | Tailscale WireGuard               | HTTPS + CF Access
               | (100.x.y.z:8085)                  ▼
               |                        [Cloudflare Edge Tunnel]
               |                                   | Local Loopback
               ▼                                   ▼ (127.0.0.1:8085)
+-------------------------------------------------------------------+
| Host Node: vivo                                                   |
|                                                                   |
|  +-------------------------------------------------------------+  |
|  | agy2http (Go Systemd Service)                               |  |
|  |  - Auth Middleware (Bearer Token)                           |  |
|  |  - Per-Conversation Mutex (sync.Map)                        |  |
|  |  - Global Semaphore (Max 3 Concurrent Processes)            |  |
|  +------------------------------+------------------------------+  |
|                                 | os/exec (Context Timeout)       |
|                                 ▼                                 |
|  +-------------------------------------------------------------+  |
|  | agy CLI Binary (/usr/local/bin/agy)                         |  |
|  |  - Working Dir: /home/<user>/agy-workspaces/<sandbox>       |  |
|  |  - Local OAuth Credentials & Session State (~/.gemini/)     |  |
|  +-------------------------------------------------------------+  |
+-------------------------------------------------------------------+
```

---

## 2. Spesifikasi Antarmuka API (API Contract)

### 2.1 Autentikasi Global
* **Header:** `Authorization: Bearer <AGY2HTTP_API_KEY>`
* **Perilaku:**
  * Berlaku untuk seluruh endpoint kecuali `GET /healthz`.
  * Perbandingan token menggunakan *constant-time comparison* (`crypto/subtle.ConstantTimeCompare`) untuk mencegah *timing attack*.
  * Jika environment variable `AGY2HTTP_API_KEY` kosong, autentikasi dilewati (hanya direkomendasikan jika terikat murni pada interface loopback/Tailscale privat).

---

### 2.2 Endpoint: Health Check
Digunakan oleh Kubernetes readiness/liveness probe, load balancer, atau monitoring uptime.

* **Method & Path:** `GET /healthz`
* **Autentikasi:** Tidak diperlukan.
* **Logika Pemrosesan:**
  1. Memeriksa keberadaan dan izin eksekusi binary `agy` pada `PATH` atau path yang dikonfigurasi (`AGY2HTTP_BIN`).
* **Respons Sukses (`200 OK`):**
  ```json
  {
    "status": "ok"
  }
  ```
* **Respons Gagal (`503 Service Unavailable`):**
  ```json
  {
    "status": "error",
    "reason": "agy binary not found"
  }
  ```

---

### 2.3 Endpoint: Execute Prompt
Menjalankan perintah single-shot atau lanjutan sesi pada `agy` CLI.

* **Method & Path:** `POST /v1/prompt`
* **Content-Type:** `application/json`
* **Request Payload:**
  ```json
  {
    "prompt": "Jelaskan struktur direktori pada workspace ini.",
    "conversation_id": "624b6bb3-2a28-4851-ad5e-f5b875213573",
    "work_dir": "/home/kelvin/agy-workspaces/project-a"
  }
  ```

| Field | Tipe | Wajib | Deskripsi & Validasi |
| :--- | :--- | :--- | :--- |
| `prompt` | `string` | **Ya** | Instruksi teks untuk agent. Tidak boleh kosong setelah `TrimSpace`. |
| `conversation_id` | `string` | Tidak | UUID sesi dari respons sebelumnya untuk melanjutkan konteks. Jika kosong, `agy` membuat sesi baru. |
| `work_dir` | `string` | Tidak | Sub-direktori kerja. Harus berada di dalam prefix `AGY2HTTP_WORKDIR`. Default: nilai `AGY2HTTP_WORKDIR`. |

* **Respons Sukses (`200 OK`):**
  Meneruskan struktur JSON tervalidasi dari output `agy`:
  ```json
  {
    "conversation_id": "624b6bb3-2a28-4851-ad5e-f5b875213573",
    "status": "SUCCESS",
    "response": "Berikut adalah struktur direktori...",
    "duration_seconds": 3.421,
    "num_turns": 1,
    "usage": {
      "input_tokens": 15800,
      "output_tokens": 120,
      "thinking_tokens": 45,
      "cache_read_tokens": 14200,
      "total_tokens": 15920
    }
  }
  ```

* **Matriks Kode Error HTTP:**

| HTTP Status | Kode Error (`error`) | Penyebab |
| :--- | :--- | :--- |
| `400 Bad Request` | `invalid json payload` / `prompt is required` / `work_dir must be inside allowed base workspace` | Payload JSON rusak, prompt kosong, atau terdeteksi percobaan *path traversal* di luar sandbox. |
| `401 Unauthorized` | `unauthorized` | Header `Authorization` tidak cocok dengan `AGY2HTTP_API_KEY`. |
| `401 Unauthorized` | `oauth_session_expired` | Output `stderr`/`stdout` dari `agy` mengindikasikan sesi OAuth Google telah kedaluwarsa dan membutuhkan re-login manual di host. |
| `429 Too Many Requests` | `server busy, max concurrent agy processes reached` | Seluruh slot semaphore penuh dan antrean menunggu melebihi batas waktu tunggu (`5 detik`). |
| `502 Bad Gateway` | `agy_execution_failed` / `invalid output format from agy` | Proses `agy` keluar dengan exit code non-zero (selain error auth), terkena timeout eksekusi, atau mengeluarkan output non-JSON. |
| `500 Internal Server Error` | `workspace initialization failed` | Gagal membuat direktori `work_dir` di filesystem host. |

---

## 3. Spesifikasi Perilaku Internal (Functional Logic)

### 3.1 Eksekusi Command & Keamanan Argumen
* Pemanggilan OS process **wajib** menggunakan `exec.CommandContext(ctx, bin, args...)` tanpa melalui shell interpreter (`sh -c`) untuk menghilangkan risiko *command injection*.
* Susunan argumen standar:
  1. `--output-format json`
  2. `--disable-slash-commands`
  3. Jika `conversation_id != ""`: tambahkan flag resume (contoh: `--resume <conversation_id>`).
  4. `-p <prompt>`

### 3.2 Manajemen Konkurensi (Two-Tier Locking)
1. **Tier 1 — Per-Conversation Mutex:**
   * Menggunakan `sync.Map` yang memetakan `conversation_id` ke `*sync.Mutex`.
   * Jika dua request datang secara bersamaan untuk `conversation_id` yang sama, request kedua akan menunggu hingga request pertama selesai menulis file state sesi di disk.
2. **Tier 2 — Global Concurrency Semaphore:**
   * Menggunakan buffered channel `make(chan struct{}, N)` (default `N = 3`).
   * Membatasi maksimal 3 proses OS `agy` aktif secara bersamaan di host `vivo`. Request yang tidak mendapat slot dalam 5 detik akan langsung ditolak dengan `HTTP 429`.

### 3.3 Parsing Output JSON Toleran
* Karena CLI terkadang mencetak peringatan (*warning*) atau log diagnostik ke `stdout` sebelum blok JSON utama, parser harus mencari indeks byte pertama karakter `{` sebelum melakukan `json.Unmarshal`.

### 3.4 Batas Waktu (Timeouts) & Integrasi Cloudflare
* **Internal Execution Timeout:** Default `85 detik` (jika diekspos melalui Cloudflare Tunnel yang memiliki batas keras `100 detik` untuk mencegah error `524 A Timeout Occurred`), atau `180 detik` jika hanya diakses melalui Tailscale privat.
* **HTTP Server WriteTimeout:** Dikonfigurasi sebesar `execTimeout + 10 detik` agar server sempat menulis respons JSON error timeout ke client sebelum koneksi ditutup.

---

## 4. Konfigurasi Environment Variables

| Variabel | Default | Deskripsi |
| :--- | :--- | :--- |
| `AGY2HTTP_ADDR` | `127.0.0.1:8085` | Alamat IP dan port bind HTTP server (gunakan IP Tailscale atau `127.0.0.1` untuk Cloudflare Tunnel). |
| `AGY2HTTP_BIN` | `agy` | Path absolut atau nama binary `agy` CLI. |
| `AGY2HTTP_WORKDIR` | `/tmp/agy2http-workspaces` | Direktori induk (*base sandbox*) yang diizinkan sebagai `cwd` eksekusi `agy`. |
| `AGY2HTTP_API_KEY` | `""` (kosong) | Secret token untuk validasi header `Authorization: Bearer`. |
| `AGY2HTTP_MAX_CONCURRENT` | `3` | Jumlah maksimal proses `agy` yang berjalan paralel. |
| `AGY2HTTP_TIMEOUT_SEC` | `85` | Batas waktu eksekusi maksimal per request dalam satuan detik. |