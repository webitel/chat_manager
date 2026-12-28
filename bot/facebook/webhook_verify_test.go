package facebook

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/webitel/chat_manager/bot"
	"github.com/webitel/chat_manager/bot/facebook/webhooks"
)

func TestWebhookVerification(t *testing.T) {
	const (
		token   = "s3cr3t"
		number  = "1158201444"
		markup  = "<b>x</b>"
		escaped = "&lt;b&gt;x&lt;/b&gt;"
	)

	tests := []struct {
		name      string
		stored    string
		query     url.Values
		challenge string
		code      int
		body      string // expected on 200 OK
	}{
		{"valid token", token, url.Values{"hub.verify_token": {token}}, number, http.StatusOK, number},
		{"valid token, markup challenge", token, url.Values{"hub.verify_token": {token}}, markup, http.StatusOK, escaped},
		{"wrong token", token, url.Values{"hub.verify_token": {"other"}}, markup, http.StatusForbidden, ""},
		{"empty token", token, url.Values{"hub.verify_token": {""}}, markup, http.StatusForbidden, ""},
		{"empty stored, empty token", "", url.Values{"hub.verify_token": {""}}, markup, http.StatusForbidden, ""},
		{"empty stored, missing token", "", url.Values{}, markup, http.StatusForbidden, ""},
		{"empty stored, some token", "", url.Values{"hub.verify_token": {token}}, markup, http.StatusForbidden, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{
				Gateway: &bot.Gateway{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
				webhook: webhooks.WebHook{Token: tt.stored},
			}
			tt.query.Set("hub.mode", "subscribe")
			tt.query.Set("hub.challenge", tt.challenge)

			// Real server: it is net/http that sniffs a missing Content-Type.
			srv := httptest.NewServer(http.HandlerFunc(c.WebHook))
			defer srv.Close()

			rsp, err := http.Get(srv.URL + "/?" + tt.query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			defer rsp.Body.Close()

			body, err := io.ReadAll(rsp.Body)
			if err != nil {
				t.Fatal(err)
			}

			if rsp.StatusCode != tt.code {
				t.Fatalf("status = %d, want %d", rsp.StatusCode, tt.code)
			}

			if got := rsp.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type = %q", got)
			}

			if got := rsp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}

			if tt.code == http.StatusOK && string(body) != tt.body {
				t.Errorf("body = %q, want %q", body, tt.body)
			}

			if strings.Contains(string(body), markup) {
				t.Errorf("body carries raw markup: %q", body)
			}
		})
	}
}
