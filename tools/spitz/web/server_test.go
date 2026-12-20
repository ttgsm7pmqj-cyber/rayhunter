package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSamples(t *testing.T) {
	dir := t.TempDir()
	m := &monitor{}
	m.sample(dir, 2, nil, false)
	if got := m.get(); got.State != "unavailable" || got.History == nil {
		t.Fatal(got)
	}
	put(t, dir, "state", "state=recording uptime_s=3")
	put(t, dir, "capture.qmdl", "private")
	put(t, dir, "warning", "window=checked total=19 skipped=2 warnings=1 uptime_s=1")
	put(t, dir, "last", "window=checked total=11 skipped=0 warnings=0 uptime_s=2")
	m.sample(dir, 5, nil, true)
	m.sample(dir, 6, nil, true)
	got := m.get()
	if got.State != "recording" || got.Bytes != 7 || got.Since != 3 || len(got.History) != 1 || got.History[0].Total != 11 || got.Warning == nil || got.Warning.Warnings != 1 {
		t.Fatal(got)
	}
	for i := 10; i < 80; i++ {
		put(t, dir, "last", fmt.Sprintf("window=empty uptime_s=%d", i))
		m.sample(dir, int64(i), nil, true)
	}
	if got = m.get(); len(got.History) != 60 || got.History[0].End != 79 || got.History[59].End != 20 || got.Warning == nil || got.History[0].Result != "empty" {
		t.Fatal(got.History)
	}
	put(t, dir, "last", "window=checked total=1 skipped=10 warnings=0 uptime_s=80")
	m.sample(dir, 130, nil, true)
	if got = m.get(); got.State != "unavailable" || got.History[0].End != 79 || got.Bytes != 0 {
		t.Fatal(got)
	}
	put(t, dir, "state", "state=needs-check uptime_s=133")
	m.sample(dir, 2000, nil, true)
	if m.get().State != "needs-check" {
		t.Fatal(m.get())
	}
}

func TestSignals(t *testing.T) {
	for _, tc := range []struct {
		data     string
		expected int
	}{
		{`{"signals":[{"timestamp":98,"rssi":-68}]}`, -68},
		{`{"signals":[{"timestamp":1,"rssi":-68}]}`, 0},
		{`{"signals":[{"timestamp":101,"rssi":-68}]}`, 0},
		{`{"signals":[{"timestamp":98,"rssi":0}]}`, 0},
		{"{}", 0},
	} {
		v := signalValue([]byte(tc.data), 100)
		if (tc.expected == 0 && v != nil) || (tc.expected != 0 && (v == nil || *v != tc.expected)) {
			t.Fatal(tc.data)
		}
	}
}

const testOrigin = "http://" + address
const testBearer = "fixture-for-test-only"

func issue(d *dashboard, method, path, host, peer, origin, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testOrigin+path, nil)
	req.Host = host
	req.RemoteAddr = peer
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	d.ServeHTTP(w, req)
	return w
}
func TestLANOnly(t *testing.T) {
	dir := t.TempDir()
	const private = "not-for-display"
	put(t, dir, "state", "state=recording uptime_s=44 extra="+private)
	put(t, dir, "capture.qmdl", private)
	put(t, dir, "warning.json", private)
	put(t, dir, "last", "window="+private+" uptime_s=48")
	d := &dashboard{status: &monitor{}, assets: map[string]file{"/": {"text/html", []byte("test-html")}}}
	d.status.sample(dir, 50, nil, false)
	const local = "192.168.8.99:50000"
	for _, tc := range []struct {
		path, host, peer, origin string
		code                     int
	}{
		{"/", address, local, "", 200},
		{"/api/spitz", address, local, "", 200},
		{"/api/spitz", address, "192.168.9.1:3041", "", 403},
		{"/api/spitz", "unexpected.example", local, "", 403},
		{"/api/spitz", address, local, "https://example.com", 403},
		{"/capture.qmdl", address, local, "", 404},
		{"/api/qmdl/a.qmdl", address, local, "", 404},
		{"/warning.json", address, local, "", 404},
		{"/control.sha256", address, local, "", 404},
		{"/api/stop-recording", address, local, testOrigin, 403},
	} {
		w := issue(d, "GET", tc.path, tc.host, tc.peer, tc.origin, "")
		if w.Code != tc.code || strings.Contains(w.Body.String(), private) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s response %d", tc.path, w.Code)
		}
	}
}
func TestOwnerControl(t *testing.T) {
	k := sha256.Sum256([]byte(testBearer))
	var actions []string
	d := &dashboard{key: k[:], status: &monitor{value: snapshot{State: "recording"}}, change: func(s string) error { actions = append(actions, s); return nil }}
	const stop = "/api/stop-recording"
	const start = "/api/start-recording"
	for _, tc := range []struct {
		method, path, origin, key string
		code                      int
	}{
		{"GET", stop, testOrigin, testBearer, 403},
		{"POST", stop, "", testBearer, 403},
		{"POST", stop, "http://example.com", testBearer, 403},
		{"POST", stop, testOrigin, "", 401},
		{"POST", stop, testOrigin, "wrong-code-does-not-work", 401},
		{"POST", start, testOrigin, testBearer, 409},
		{"POST", stop, testOrigin, testBearer, 202},
		{"POST", stop, testOrigin, testBearer, 409},
	} {
		w := issue(d, tc.method, tc.path, address, "192.168.8.3:4222", tc.origin, tc.key)
		if w.Code != tc.code {
			t.Fatalf("expected %d got %d", tc.code, w.Code)
		}
	}
	if len(actions) != 1 || actions[0] != "stop" {
		t.Fatal(actions)
	}
	d.status.value.State = "needs-check"
	d.nextAction = d.nextAction.Add(-10000000000)
	if w := issue(d, "POST", start, address, "192.168.8.3:4222", testOrigin, testBearer); w.Code != 409 {
		t.Fatal(w.Code)
	}
	d.status.value.State = "stopped"
	if w := issue(d, http.MethodPost, start, address, "192.168.8.3:4222", testOrigin, testBearer); w.Code != 202 || actions[1] != "start" {
		t.Fatal(w.Code)
	}
}
