package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWarningLine(t *testing.T) {
	good := "window=checked total=6 skipped=0 warnings=1 uptime_s=70\n"
	if warningTime([]byte(good), 71) != 70 {
		t.Fatal("positive checked summary missing")
	}
	for _, s := range []string{"", strings.TrimSpace(good), good + good, "x" + good,
		strings.Replace(good, "checked", "failed", 1), strings.Replace(good, "warnings=1", "warnings=0", 1),
		strings.Replace(good, "skipped=0", "skipped=7", 1), strings.Replace(good, "total=6", "total=0", 1),
		strings.Replace(good, "70", "72", 1), strings.Replace(good, "70", "0", 1)} {
		if warningTime([]byte(s), 71) != 0 {
			t.Fatal("invalid summary accepted")
		}
	}
	if warningTime([]byte(good), 70+expiry) != 0 {
		t.Fatal("stale warning")
	}
}

func TestPositiveSummaryToForm(t *testing.T) {
	c := credentials{senderDummyToken, senderDummyUser, "Phone"}
	posts := 0
	post := func() string {
		return sendWithTransport(c, false, senderRoundTripper(func(req *http.Request) (*http.Response, error) {
			posts++
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if len(req.PostForm) != 5 || req.PostForm.Get("device") != "Phone" || req.PostForm.Get("title") != "Rayhunter warning" ||
				req.PostForm.Get("message") != "Your router detected a Rayhunter warning. Review the local dashboard." {
				t.Fatal("unexpected outbound content")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{\"status\":1}"))}, nil
		}))
	}
	d := delivery{Seen: 30}
	save := func() error { return nil }
	for _, now := range []int64{91, 92, 400, 500} {
		when := warningTime([]byte("window=checked total=123 skipped=0 warnings=2 uptime_s=90\n"), now)
		if err := d.advance(now, when, save, post); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 || d.Result != "accepted" {
		t.Fatal("expected one successful request")
	}
}

func TestCoalescingAndRestart(t *testing.T) {
	var s state
	s.Paired = true
	s.Warning.Seen = 80
	var checkpoint []byte
	save := func() error { var err error; checkpoint, err = json.Marshal(s); return err }
	posts := 0
	post := func() string { posts++; return "accepted" }
	for _, p := range [][2]int64{{81, 80}, {151, 150}, {221, 220}, {281, 280}, {450, 280}} {
		if err := s.Warning.advance(p[0], p[1], save, post); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 || s.Warning.Pending != 280 {
		t.Fatal("coalescing failed")
	}
	if err := s.Warning.advance(451, 280, save, post); err != nil {
		t.Fatal(err)
	}
	if posts != 2 || s.Warning.Pending != 0 {
		t.Fatal("missing second delivery")
	}
	// Simulate a kill after transmission but before the final state update.
	var reloaded state
	if err := json.Unmarshal(checkpoint, &reloaded); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Warning.advance(900, 280, save, post); err != nil {
		t.Fatal(err)
	}
	if posts != 2 || reloaded.Warning.Result != "uncertain" {
		t.Fatal("duplicate on restart")
	}
}

func TestOffline(t *testing.T) {
	d := delivery{}
	posts := 0
	post := func() string {
		posts++
		if posts == 7 {
			return "accepted"
		}
		return "unavailable"
	}
	save := func() error { return nil }
	for i, now := range []int64{100, 130, 190, 310, 550, 850, 1150} {
		if i > 0 {
			if err := d.advance(now-1, now-1, save, post); err != nil {
				t.Fatal(err)
			}
		}
		if posts != i {
			t.Fatal("retried too soon")
		}
		if err := d.advance(now, now, save, post); err != nil {
			t.Fatal(err)
		}
		if posts != i+1 {
			t.Fatal("missing attempt")
		}
	}
	if d.Result != "accepted" || d.Pending != 0 {
		t.Fatal("no recovery")
	}
	d = delivery{Pending: 70, Seen: 70}
	if err := d.advance(expiry+70, 0, save, post); err != nil {
		t.Fatal(err)
	}
	if d.Result != "expired" || posts != 7 {
		t.Fatal("expired delivery sent")
	}
}

func TestNoRetryOrUnsafePost(t *testing.T) {
	for _, result := range []string{"rejected", "uncertain", "accepted"} {
		var d delivery
		posts := 0
		for _, now := range []int64{100, 450, 800} {
			if err := d.advance(now, 90, func() error { return nil }, func() string { posts++; return result }); err != nil {
				t.Fatal(err)
			}
		}
		if posts != 1 {
			t.Fatal("duplicate delivery")
		}
	}
	var d delivery
	err := d.advance(100, 90, func() error { return errors.New("state write failed") }, func() string { t.Fatal("posted without durable marker"); return "" })
	if err == nil {
		t.Fatal("missing state failure")
	}
}
