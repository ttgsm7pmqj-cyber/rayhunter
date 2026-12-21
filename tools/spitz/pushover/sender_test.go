package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	senderDummyToken = "TestToken012345678901234567890"
	senderDummyUser  = "TestUserA012345678901234567890"
)

type senderRoundTripper func(*http.Request) (*http.Response, error)

func (f senderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func TestSenderCredentialValidation(t *testing.T) {
	tests := []struct {
		name string
		c    credentials
		want bool
	}{
		{"optional device", credentials{senderDummyToken, senderDummyUser, ""}, true},
		{"allowed characters", credentials{senderDummyToken, senderDummyUser, "Phone_1-AB"}, true},
		{"longest device", credentials{senderDummyToken, senderDummyUser, strings.Repeat("a", 25)}, true},
		{"short token", credentials{senderDummyToken[:29], senderDummyUser, ""}, false},
		{"invalid user", credentials{senderDummyToken, senderDummyUser[:29] + "_", ""}, false},
		{"non-ASCII token", credentials{senderDummyToken[:28] + "é", senderDummyUser, ""}, false},
		{"newline", credentials{senderDummyToken, senderDummyUser, "Phone\n"}, false},
		{"multiple devices", credentials{senderDummyToken, senderDummyUser, "Phone,Tablet"}, false},
		{"long device", credentials{senderDummyToken, senderDummyUser, strings.Repeat("a", 26)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.valid(); got != tt.want {
				t.Errorf("valid() = %v, want %v", got, tt.want)
			}
		})
	}

	var c credentials
	if err := json.Unmarshal([]byte(`{"token":"`+senderDummyToken+`","user":"`+senderDummyUser+`","device":"Phone"}`), &c); err != nil {
		t.Fatal(err)
	}
	if c != (credentials{senderDummyToken, senderDummyUser, "Phone"}) {
		t.Fatal("credential fields did not decode")
	}
}

func TestSenderForm(t *testing.T) {
	for _, tt := range []struct {
		name    string
		test    bool
		device  string
		title   string
		message string
	}{
		{"warning", false, "", "Rayhunter warning", "Your router detected a Rayhunter warning. Review the local dashboard."},
		{"test", true, "Phone", "Rayhunter test", "Test notification from your router. No warning was detected by this test."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := credentials{senderDummyToken, senderDummyUser, tt.device}
			transport := senderRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPost || req.URL.String() != "https://api.pushover.net/1/messages.json" {
					t.Fatal("expected POST to the fixed HTTPS API endpoint")
				}
				if req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.GetBody != nil {
					t.Fatal("expected a non-replayable form request")
				}
				deadline, ok := req.Context().Deadline()
				if !ok || !deadline.After(time.Now()) || time.Until(deadline) > pushoverTimeout {
					t.Fatal("expected a bounded request deadline")
				}
				if err := req.ParseForm(); err != nil {
					t.Fatal(err)
				}
				expected := url.Values{
					"token":   {senderDummyToken},
					"user":    {senderDummyUser},
					"title":   {tt.title},
					"message": {tt.message},
				}
				if tt.device != "" {
					expected.Set("device", tt.device)
				}
				if !reflect.DeepEqual(req.PostForm, expected) {
					t.Fatal("unexpected form fields or notification content")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":1}`))}, nil
			})
			if got := sendWithTransport(c, tt.test, transport); got != "accepted" {
				t.Errorf("got %q, want accepted", got)
			}
		})
	}
}

func TestSenderResponseClassification(t *testing.T) {
	tests := []struct {
		name string
		code int
		body string
		want string
	}{
		{"queued", 200, `{"status":1,"request":"example"}`, "accepted"},
		{"max body", 200, `{"status":1}` + strings.Repeat(" ", pushoverResponseLimit-len(`{"status":1}`)), "accepted"},
		{"oversized body", 200, `{"status":1}` + strings.Repeat(" ", pushoverResponseLimit), "uncertain"},
		{"explicit rejection", 200, `{"status":0,"errors":["example"]}`, "rejected"},
		{"unexpected numeric status", 200, `{"status":2}`, "rejected"},
		{"malformed response", 200, `{"status":1`, "uncertain"},
		{"multiple responses", 200, `{"status":1} {}`, "uncertain"},
		{"missing status", 200, `{}`, "uncertain"},
		{"string status", 200, `{"status":"1"}`, "uncertain"},
		{"null status", 200, `{"status":null}`, "uncertain"},
		{"unexpected 2xx", 201, `{"status":1}`, "uncertain"},
		{"redirect", 307, `{"status":1}`, "uncertain"},
		{"bad request", 400, `{"status":1}`, "rejected"},
		{"quota", 429, "", "rejected"},
		{"server error", 500, "", "unavailable"},
		{"service unavailable", 503, "", "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			transport := senderRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: tt.code,
					Header:     http.Header{"Location": {"https://example.invalid/"}},
					Body:       io.NopCloser(strings.NewReader(tt.body)),
				}, nil
			})
			c := credentials{Token: senderDummyToken, User: senderDummyUser}
			if got := sendWithTransport(c, false, transport); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if calls != 1 {
				t.Errorf("attempts = %d, want 1", calls)
			}
		})
	}
}

func TestSenderTransportFailure(t *testing.T) {
	c := credentials{Token: senderDummyToken, User: senderDummyUser}
	for _, tt := range []struct {
		connected bool
		want      string
	}{
		{false, "unavailable"},
		{true, "uncertain"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			calls := 0
			transport := senderRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				if tt.connected {
					httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
				}
				return nil, errors.New("fabricated transport failure")
			})
			if got := sendWithTransport(c, true, transport); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if calls != 1 {
				t.Errorf("attempts = %d, want 1", calls)
			}
		})
	}
	transport := senderRoundTripper(func(req *http.Request) (*http.Response, error) {
		t.Fatal("transport was called with invalid credentials")
		return nil, nil
	})
	if got := sendWithTransport(credentials{}, true, transport); got != "rejected" {
		t.Errorf("got %q, want rejected", got)
	}
}
