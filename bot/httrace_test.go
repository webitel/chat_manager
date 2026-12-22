package bot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTransportDump_KeepsRequestBody(t *testing.T) {
	t.Parallel()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		got = string(b)
	}))
	defer srv.Close()

	client := &http.Client{Transport: &TransportDump{Transport: http.DefaultTransport, WithBody: true}}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/bot123:ABC/send", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer res.Body.Close()

	if got != "payload" {
		t.Errorf("server got body %q, want %q", got, "payload")
	}
}
