package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

const (
	pushoverURL           = "https://api.pushover.net/1/messages.json"
	pushoverTimeout       = 10 * time.Second
	pushoverResponseLimit = 4096
)

var (
	pushoverKeyPattern    = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	pushoverDevicePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{0,25}$`)
)

type credentials struct {
	Token  string `json:"token"`
	User   string `json:"user"`
	Device string `json:"device"`
}

func (c credentials) valid() bool {
	return pushoverKeyPattern.MatchString(c.Token) &&
		pushoverKeyPattern.MatchString(c.User) &&
		pushoverDevicePattern.MatchString(c.Device)
}

func send(c credentials, test bool) string {
	// Use a direct, fresh connection for each POST, with normal TLS verification.
	transport := &http.Transport{
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
	}
	return sendWithTransport(c, test, transport)
}

func sendWithTransport(c credentials, test bool, transport http.RoundTripper) string {
	if !c.valid() {
		return "rejected"
	}

	title, message := "Rayhunter warning", "Your router detected a Rayhunter warning. Review the local dashboard."
	if test {
		title, message = "Rayhunter test", "Test notification from your router. No warning was detected by this test."
	}
	form := url.Values{
		"token":   {c.Token},
		"user":    {c.User},
		"title":   {title},
		"message": {message},
	}
	if c.Device != "" {
		form.Set("device", c.Device)
	}

	ctx, cancel := context.WithTimeout(context.Background(), pushoverTimeout)
	defer cancel()
	var mayHaveSent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// A timeout after the connection is ready can race the write callback.
		GotConn: func(httptrace.GotConnInfo) { mayHaveSent.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pushoverURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "unavailable"
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.GetBody = nil

	// RoundTrip performs one transaction without following redirects.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if mayHaveSent.Load() {
			return "uncertain"
		}
		return "unavailable"
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return "rejected"
	case resp.StatusCode >= 500 && resp.StatusCode < 600:
		return "unavailable"
	case resp.StatusCode != http.StatusOK:
		return "uncertain"
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, pushoverResponseLimit+1))
	if err != nil || len(body) > pushoverResponseLimit {
		return "uncertain"
	}
	var result struct {
		Status *int `json:"status"`
	}
	if err := json.Unmarshal(body, &result); err != nil || result.Status == nil {
		return "uncertain"
	}
	if *result.Status != 1 {
		return "rejected"
	}
	return "accepted"
}
