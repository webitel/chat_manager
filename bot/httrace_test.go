package bot

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/micro/micro/v3/service/logger"
)

type captureLogger struct {
	logger.Logger

	out strings.Builder
}

func (l *captureLogger) Logf(_ logger.Level, format string, v ...any) {
	fmt.Fprintf(&l.out, format, v...)
}

func TestTransportDump_OmitsBodies(t *testing.T) {
	const (
		reqBody = "client_secret=request-secret"
		resBody = `{"access_token":"response-secret"}`
	)

	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			log := &captureLogger{Logger: logger.DefaultLogger}
			logger.DefaultLogger = log

			t.Cleanup(func() { logger.DefaultLogger = log.Logger })

			var got string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
				}

				got = string(b)

				w.WriteHeader(status)

				if _, err := io.WriteString(w, resBody); err != nil {
					t.Errorf("write response body: %v", err)
				}
			}))
			defer srv.Close()

			client := &http.Client{Transport: &TransportDump{Transport: http.DefaultTransport}}

			res, err := client.Post(srv.URL+"/bot123:ABC/send", "application/x-www-form-urlencoded", strings.NewReader(reqBody))
			if err != nil {
				t.Fatalf("post: %v", err)
			}
			defer res.Body.Close()

			b, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatalf("read response body: %v", err)
			}

			if got != reqBody {
				t.Errorf("server got body %q, want %q", got, reqBody)
			}

			if string(b) != resBody {
				t.Errorf("client got body %q, want %q", b, resBody)
			}

			dump := log.out.String()
			if !strings.Contains(dump, "/botREDACTED/send") {
				t.Errorf("request line missing in dump: %s", dump)
			}

			for _, secret := range []string{"request-secret", "response-secret", "123:ABC"} {
				if strings.Contains(dump, secret) {
					t.Errorf("dump leaks %q: %s", secret, dump)
				}
			}
		})
	}
}
