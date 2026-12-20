package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	address = "192.168.8.1:8081"
	root    = "/usr/local/lib/rayhunter-web"
	service = "/etc/init.d/rayhunter"
)

var subnet = netip.MustParsePrefix("192.168.8.0/24")

type file struct {
	mime string
	data []byte
}
type dashboard struct {
	status      *monitor
	assets      map[string]file
	key         []byte
	change      func(string) error
	controlLock sync.Mutex
	nextAction  time.Time
}

func loadFiles() (map[string]file, error) {
	assets := make(map[string]file)
	for _, name := range []string{"index.html.gz", "favicon.png", "rayhunter_text.png", "rayhunter_orca_only.png"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		if name == "index.html.gz" {
			assets["/"] = file{"text/html; charset=utf-8", data}
		} else {
			assets["/"+name] = file{"image/png", data}
		}
	}
	return assets, nil
}
func controlKey() []byte {
	data, err := os.ReadFile(filepath.Join(root, "control.sha256"))
	if err != nil {
		return nil
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(key) != sha256.Size {
		return nil
	}
	return key
}

func changeRecording(action string) error {
	if action != "stop" && action != "start" {
		return errors.New("unknown action")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, service, action)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return cmd.Run()
}

func (d *dashboard) control(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost || r.Header.Get("Origin") != "http://"+address || r.ContentLength != 0 || len(d.key) != sha256.Size {
		http.Error(w, "Request refused", http.StatusForbidden)
		return
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	candidate := sha256.Sum256([]byte(bearer))
	if !ok || len(bearer) < 16 || subtle.ConstantTimeCompare(candidate[:], d.key) != 1 {
		http.Error(w, "Owner code required", http.StatusUnauthorized)
		return
	}
	if !d.controlLock.TryLock() {
		http.Error(w, "Busy", http.StatusConflict)
		return
	}
	defer d.controlLock.Unlock()
	state := d.status.get().State
	if time.Now().Before(d.nextAction) || (action == "start" && state != "stopped") ||
		(action == "stop" && (state == "stopped" || state == "needs-check" || state == "check-installation" || state == "unavailable")) {
		http.Error(w, "Check recording status", http.StatusConflict)
		return
	}
	if err := d.change(action); err != nil {
		http.Error(w, "Service unavailable", http.StatusServiceUnavailable)
		return
	}
	d.nextAction = time.Now().Add(2 * time.Second)
	w.WriteHeader(http.StatusAccepted)
}

func (d *dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	// SvelteKit's inline bundle needs inline styles and script. All dynamic
	// values arrive as JSON. No remote origins, cross-site embeds or forms.
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; font-src 'self' data:; frame-ancestors 'none'; form-action 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if err != nil || !subnet.Contains(peer.Addr()) || r.Host != address || (origin != "" && origin != "http://"+address) ||
		(site != "" && site != "none" && site != "same-origin" && r.URL.Path != "/") {
		http.Error(w, "Local access only", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/api/start-recording":
		d.control(w, r, "start")
		return
	case "/api/stop-recording":
		d.control(w, r, "stop")
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		http.Error(w, "Read only", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/api/spitz":
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.status.get())
	case "/index.html", "/dashboard", "/dashboard/", "/dashboard.html":
		http.Redirect(w, r, "/", http.StatusFound)
	default:
		asset, ok := d.assets[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/" {
			h.Set("Content-Encoding", "gzip")
		}
		h.Set("Content-Type", asset.mime)
		h.Set("Content-Length", fmt.Sprint(len(asset.data)))
		_, _ = w.Write(asset.data)
	}
}
