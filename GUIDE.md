# Developer & Operations Guide: `agy2http`

Panduan ini mencakup struktur kode, langkah build, instalasi sebagai `systemd` service di node host `vivo`, integrasi ke cluster Kubernetes (K3s) via Tailscale, serta eksposur aman ke internet menggunakan Cloudflare Tunnel.

---

## 1. Prasyarat (Prerequisites)

1. **Go Toolchain:** Go versi `1.22+` terinstal di mesin development atau langsung di node `vivo` (dibutuhkan untuk fitur *enhanced routing* `POST /v1/prompt` pada `net/http.ServeMux`).
2. **`agy` CLI Terinstal & Terautentikasi:**
   Pastikan `agy` sudah terpasang di node `vivo` dan sudah login OAuth menggunakan user Linux yang akan menjalankan service (misal user `kelvin`):
   ```bash
   which agy
   agy --help   # Verifikasi nama flag untuk melanjutkan sesi (misal: --resume atau --session)
   agy --output-format json --disable-slash-commands -p "ping"
   ```
3. **Jaringan:** `tailscaled` aktif di `vivo` (untuk akses K3s internal) dan/atau `cloudflared` terinstal (jika mengekspos ke internet publik).

---

## 2. Struktur Proyek & Implementasi Kode

Buat direktori proyek `agy2http` dan inisialisasi Go module:

```bash
mkdir -p agy2http && cd agy2http
go mod init github.com/kanggara75/agy2http
```

Simpan kode berikut ke dalam file `main.go`:

```go
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// Sesuaikan dengan flag resume pada output `agy --help` (misal: "--resume" atau "--session")
	resumeFlag = "--resume"
)

type ChatRequest struct {
	Prompt         string `json:"prompt"`
	ConversationID string `json:"conversation_id,omitempty"`
	WorkDir        string `json:"work_dir,omitempty"`
}

type AgyCLIOutput struct {
	ConversationID  string         `json:"conversation_id"`
	Status          string         `json:"status"`
	Response        string         `json:"response"`
	DurationSeconds float64        `json:"duration_seconds"`
	NumTurns        int            `json:"num_turns"`
	Usage           map[string]any `json:"usage"`
}

type Server struct {
	agyBin         string
	defaultWorkDir string
	apiKey         string
	execTimeout    time.Duration
	sem            chan struct{}
	convLocks      sync.Map // map[string]*sync.Mutex
}

func (s *Server) getConvLock(convID string) *sync.Mutex {
	val, _ := s.convLocks.LoadOrStore(convID, &sync.Mutex{})
	return val.(*sync.Mutex)
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.apiKey == "" {
			next(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		expected := "Bearer " + s.apiKey
		if subtle.ConstantTimeCompare([]byte(auth), []byte(expected)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if _, err := exec.LookPath(s.agyBin); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"error","reason":"agy binary not found"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) handlePrompt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid json payload"}`))
		return
	}

	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"prompt is required"}`))
		return
	}

	// Validasi workDir agar tetap berada dalam batas direktori sandbox
	workDir := s.defaultWorkDir
	if req.WorkDir != "" {
		cleanDir := filepath.Clean(req.WorkDir)
		baseClean := filepath.Clean(s.defaultWorkDir)
		if cleanDir != baseClean && !strings.HasPrefix(cleanDir, baseClean+string(os.PathSeparator)) {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"work_dir must be inside allowed base workspace"}`))
			return
		}
		workDir = cleanDir
	}

	if err := os.MkdirAll(workDir, 0o750); err != nil {
		slog.Error("failed to ensure workdir", "dir", workDir, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"workspace initialization failed"}`))
		return
	}

	// 1. Per-session lock mencegah korupsi state jika conversation_id yang sama dipanggil paralel
	if req.ConversationID != "" {
		mu := s.getConvLock(req.ConversationID)
		mu.Lock()
		defer mu.Unlock()
	}

	// 2. Global concurrency limit
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-time.After(5 * time.Second):
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":"server busy, max concurrent agy processes reached"}`))
		return
	}

	// 3. Susun argumen eksekusi CLI tanpa shell wrapper
	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
	}
	if req.ConversationID != "" {
		args = append(args, resumeFlag, req.ConversationID)
	}
	args = append(args, "-p", req.Prompt)

	ctx, cancel := context.WithTimeout(r.Context(), s.execTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.agyBin, args...)
	cmd.Dir = workDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		slog.Error("agy execution failed",
			"duration", elapsed,
			"conversation_id", req.ConversationID,
			"error", err,
			"stderr", errMsg,
		)

		lowerErr := strings.ToLower(errMsg + " " + stdout.String())
		if strings.Contains(lowerErr, "login") || strings.Contains(lowerErr, "oauth") || strings.Contains(lowerErr, "unauthenticated") {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{
				"error":  "oauth_session_expired",
				"detail": "agy requires interactive OAuth re-authentication on host",
			})
			return
		}

		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{
			"error":  "agy_execution_failed",
			"detail": errMsg,
		})
		return
	}

	rawOut := stdout.Bytes()
	jsonStart := bytes.IndexByte(rawOut, '{')
	if jsonStart == -1 {
		slog.Error("non-json output from agy", "stdout", string(rawOut))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"invalid output format from agy"}`))
		return
	}

	var parsed AgyCLIOutput
	if err := json.Unmarshal(rawOut[jsonStart:], &parsed); err != nil {
		slog.Error("failed to unmarshal agy json", "error", err, "raw", string(rawOut[jsonStart:]))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"failed to parse agy response"}`))
		return
	}

	slog.Info("agy execution completed",
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
	)

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(parsed)
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func main() {
	listenAddr := envOrDefault("AGY2HTTP_ADDR", "127.0.0.1:8085")
	agyBin := envOrDefault("AGY2HTTP_BIN", "agy")
	baseWorkDir := envOrDefault("AGY2HTTP_WORKDIR", "/tmp/agy2http-workspaces")
	apiKey := os.Getenv("AGY2HTTP_API_KEY")
	maxConcurrent := envIntOrDefault("AGY2HTTP_MAX_CONCURRENT", 3)
	timeoutSec := envIntOrDefault("AGY2HTTP_TIMEOUT_SEC", 85)

	execTimeout := time.Duration(timeoutSec) * time.Second

	srv := &Server{
		agyBin:         agyBin,
		defaultWorkDir: baseWorkDir,
		apiKey:         apiKey,
		execTimeout:    execTimeout,
		sem:            make(chan struct{}, maxConcurrent),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", srv.handleHealthz)
	mux.HandleFunc("POST /v1/prompt", srv.authMiddleware(srv.handlePrompt))

	httpServer := &http.Server{
		Addr:         listenAddr,
		Handler:      mux,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: execTimeout + 10*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		slog.Info("starting agy2http",
			"addr", listenAddr,
			"workdir", baseWorkDir,
			"max_concurrent", maxConcurrent,
			"timeout_sec", timeoutSec,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server error", "error", err)
			os.Exit(1)
		}
	}()

	<-stop
	slog.Info("shutting down agy2http gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
}
```

---

## 3. Build & Deployment di Host `vivo` (`systemd`)

### 3.1 Kompilasi & Instalasi Binary
```bash
go build -ldflags="-s -w" -o agy2http .
sudo mv agy2http /usr/local/bin/agy2http
sudo chmod 755 /usr/local/bin/agy2http
```

### 3.2 Konfigurasi `systemd` Unit
Buat file `/etc/systemd/system/agy2http.service`.  
*Catatan:* Jika ingin diakses **baik oleh K3s (Tailscale IP) maupun Cloudflare Tunnel (`127.0.0.1`)**, jalankan service di `0.0.0.0:8085` **hanya jika firewall (`ufw`/`nftables`) memblokir port `8085` pada interface publik (`eth0`)**, atau jalankan 2 instance/reverse proxy lokal (Caddy/Nginx) di `vivo` yang meneruskan traffic dari `127.0.0.1` dan IP Tailscale ke `agy2http`.

```ini
[Unit]
Description=agy2http - Antigravity CLI to HTTP Bridge
After=network-online.target tailscaled.service
Wants=network-online.target tailscaled.service

[Service]
Type=simple
# Wajib menggunakan user yang memiliki sesi login OAuth agy
User=kelvin
Group=kelvin

# Ganti 100.x.y.z dengan IP Tailscale node vivo, atau 127.0.0.1 jika hanya via Cloudflare Tunnel
Environment="AGY2HTTP_ADDR=100.x.y.z:8085"
Environment="AGY2HTTP_BIN=/usr/local/bin/agy"
Environment="AGY2HTTP_WORKDIR=/home/kelvin/agy-workspaces"
Environment="AGY2HTTP_API_KEY=ganti-dengan-token-hasil-openssl-rand-hex-32"
Environment="AGY2HTTP_MAX_CONCURRENT=3"
Environment="AGY2HTTP_TIMEOUT_SEC=85"

ExecStart=/usr/local/bin/agy2http
Restart=on-failure
RestartSec=5s

# Hardening tambahan di level systemd
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

Aktifkan dan jalankan service:
```bash
mkdir -p /home/kelvin/agy-workspaces
sudo systemctl daemon-reload
sudo systemctl enable --now agy2http
sudo journalctl -u agy2http -f
```

---

## 4. Integrasi dengan Cluster Kubernetes (K3s)

Agar Pod di cluster K3s (seperti Hermes Agent) dapat memanggil `agy2http` menggunakan DNS internal Kubernetes tanpa hardcode IP Tailscale, terapkan manifest berikut:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: agy2http
  namespace: ai
spec:
  ports:
    - name: http
      protocol: TCP
      port: 8085
      targetPort: 8085
---
apiVersion: v1
kind: Endpoints
metadata:
  name: agy2http
  namespace: ai
subsets:
  - addresses:
      - ip: 100.x.y.z # Ganti dengan IP Tailscale node vivo
    ports:
      - name: http
        port: 8085
```

URL internal yang dapat dipanggil dari dalam Pod K3s:
`http://agy2http.ai.svc.cluster.local:8085/v1/prompt`

---

## 5. Eksposur Aman ke Internet (Cloudflare Tunnel + Zero Trust)

Jika endpoint perlu diakses dari internet publik (misalnya `https://agy.kanggara.my.id`):

1. **Konfigurasi Ingress `cloudflared` di `vivo` (`/etc/cloudflared/config.yml`):**
   ```yaml
   tunnel: <TUNNEL-UUID>
   credentials-file: /etc/cloudflared/<TUNNEL-UUID>.json

   ingress:
     - hostname: agy.kanggara.my.id
       service: http://100.x.y.z:8085 # Atau http://127.0.0.1:8085
       originRequest:
         connectTimeout: 10s
     - service: http_status:404
   ```
2. **Aktifkan Cloudflare Access (Zero Trust):**
   * Di dashboard **Cloudflare Zero Trust > Access > Applications**, buat aplikasi *Self-hosted* untuk `agy.kanggara.my.id`.
   * Tambahkan kebijakan (*Policy*) bertipe **Service Auth** menggunakan **Service Token**.
   * Client eksternal wajib menyertakan header berikut di setiap request:
     * `CF-Access-Client-Id: <client-id>`
     * `CF-Access-Client-Secret: <client-secret>`
     * `Authorization: Bearer <AGY2HTTP_API_KEY>`

---

## 6. Pengujian & Pemeliharaan (Testing & Runbook)

### 6.1 Pengujian via `curl`
**Request Pertama (Sesi Baru):**
```bash
curl -s -X POST http://100.x.y.z:8085/v1/prompt \
  -H "Authorization: Bearer <AGY2HTTP_API_KEY>" \
  -H "Content-Type: application/json" \
  -d '{"prompt": "Halo, sebutkan 1 angka acak antara 1-100."}' | jq
```

**Request Kedua (Melanjutkan Konteks dengan `conversation_id`):**
```bash
curl -s -X POST http://100.x.y.z:8085/v1/prompt \
  -H "Authorization: Bearer <AGY2HTTP_API_KEY>" \
  -H "Content-Type: application/json" \
  -d '{
    "conversation_id": "<UUID_DARI_RESPONS_PERTAMA>",
    "prompt": "Kalikan angka yang barusan kamu sebutkan dengan 2."
  }' | jq
```

### 6.2 Penanganan Sesi OAuth Kedaluwarsa (`HTTP 401 oauth_session_expired`)
Jika monitoring atau client menerima respons `{"error": "oauth_session_expired"}`:
1. SSH ke node `vivo` menggunakan user `kelvin` (dengan port-forwarding jika dibutuhkan oleh callback OAuth):
   ```bash
   ssh -L 8888:localhost:8888 kelvin@<ip-vivo>
   ```
2. Jalankan `agy` secara interaktif dan selesaikan alur login OAuth di browser:
   ```bash
   agy
   ```
3. Setelah login berhasil, keluar dari sesi interaktif (`/exit` atau `Ctrl+C`). Tidak perlu me-restart `agy2http.service` karena pemanggilan `exec.CommandContext` berikutnya akan langsung membaca file kredensial OAuth yang baru diperbarui.