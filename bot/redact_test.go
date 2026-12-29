package bot

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "telegram method",
			in:   "https://api.telegram.org/bot123456:AAH-x_yz/sendMessage",
			want: "https://api.telegram.org/botREDACTED/sendMessage",
		},
		{
			name: "telegram file",
			in:   "https://api.telegram.org/file/bot123456:AAH-x_yz/photos/file_1.jpg",
			want: "https://api.telegram.org/file/botREDACTED/photos/file_1.jpg",
		},
		{
			name: "graph query token",
			in:   "https://graph.facebook.com/v19.0/me?access_token=EAAB&appsecret_proof=abc&fields=name",
			want: "https://graph.facebook.com/v19.0/me?access_token=REDACTED&appsecret_proof=REDACTED&fields=name",
		},
		{
			name: "user info",
			in:   "https://user:pass@example.com/hook",
			want: "https://REDACTED@example.com/hook",
		},
		{
			name: "nothing secret",
			in:   "https://example.com/hook?b=2&a=1",
			want: "https://example.com/hook?b=2&a=1",
		},
		{
			name: "bot word in path",
			in:   "https://example.com/bots/telegram",
			want: "https://example.com/bots/telegram",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u, err := url.Parse(tt.in)
			if err != nil {
				t.Fatalf("parse %q: %v", tt.in, err)
			}

			if got := RedactURL(u).String(); got != tt.want {
				t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}

			if u.String() != tt.in {
				t.Errorf("RedactURL mutated input: %q", u.String())
			}
		})
	}
}

func TestRedactHeader(t *testing.T) {
	t.Parallel()

	h := http.Header{}
	h.Set("Authorization", "Bearer EAABsecret")
	h.Set("X-Viber-Auth-Token", "viber-secret")
	h.Set("Content-Type", "application/json")

	got := redactHeader(h)

	if v := got.Get("Authorization"); v != "Bearer REDACTED" {
		t.Errorf("Authorization = %q", v)
	}

	if v := got.Get("X-Viber-Auth-Token"); v != "REDACTED" {
		t.Errorf("X-Viber-Auth-Token = %q", v)
	}

	if v := got.Get("Content-Type"); v != "application/json" {
		t.Errorf("Content-Type = %q", v)
	}

	if v := h.Get("Authorization"); v != "Bearer EAABsecret" {
		t.Errorf("source header mutated: %q", v)
	}
}

func TestRedactURLError(t *testing.T) {
	t.Parallel()

	cause := errors.New("connection refused")
	err := &url.Error{Op: "Post", URL: "https://api.telegram.org/bot123:ABC/getMe", Err: cause}

	got := RedactURLError(err)

	if strings.Contains(got.Error(), "123:ABC") {
		t.Errorf("token leaked: %v", got)
	}

	if !errors.Is(got, cause) {
		t.Errorf("cause lost: %v", got)
	}

	plain := errors.New("plain")
	if RedactURLError(plain) != plain {
		t.Errorf("non-url error changed")
	}

	if RedactURLError(nil) != nil {
		t.Errorf("nil error changed")
	}
}
