package webchat

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	pb "github.com/webitel/chat_manager/api/proto/bot"
	"github.com/webitel/chat_manager/bot"
)

func TestWebChat_LeaveTimeout(t *testing.T) {
	const readTimeout = 400 * time.Millisecond // ping every 360ms

	tests := []struct {
		name     string
		returnAt time.Duration // 0: the visitor does not come back; else stays 300ms more
		checkAt  time.Duration
		wantOpen bool
	}{
		{name: "open within read timeout after leave", checkAt: 600 * time.Millisecond, wantOpen: true},
		{name: "closed after read timeout since leave", checkAt: 900 * time.Millisecond, wantOpen: false},
		{name: "open after return in time and leave again", returnAt: 500 * time.Millisecond, checkAt: 1000 * time.Millisecond, wantOpen: true},
		{name: "closed after read timeout since the second leave", returnAt: 500 * time.Millisecond, checkAt: 1300 * time.Millisecond, wantOpen: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gate := &bot.Gateway{
				Bot:     &pb.Bot{Metadata: map[string]string{"allow_origin": "*"}},
				Log:     slog.New(slog.DiscardHandler),
				RWMutex: new(sync.RWMutex),
			}

			provider, err := New(gate, nil)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}

			srv := provider.(*WebChatBot)
			srv.ReadTimeout = readTimeout

			// as WebHook: a new room unless the chat is still running
			var (
				first *webChat
				mx    sync.Mutex
			)

			hs := httptest.NewServer(http.HandlerFunc(func(rsp http.ResponseWriter, req *http.Request) {
				conn, err := srv.Websocket.Upgrade(rsp, req, nil)
				if err != nil {
					return
				}

				srv.RLock()
				room := srv.chat["cid"]
				srv.RUnlock()

				if room == nil {
					room = &webChat{
						Bot: srv,
						Channel: &bot.Channel{
							ChatID:    "cid",
							ChannelID: "ch-1",
							Gateway:   gate,
							Log:       gate.Log,
						},
						send: make(chan func(), 1),
						done: make(chan struct{}),
						msgi: make(map[int64]int),
					}

					mx.Lock()
					if first == nil {
						first = room
					}
					mx.Unlock()
				}

				srv.join(room, conn)
			}))
			defer hs.Close()

			start := time.Now()
			// leave just before the first ping tick
			visit(t, hs.URL, 300*time.Millisecond)

			if tt.returnAt > 0 {
				time.Sleep(time.Until(start.Add(tt.returnAt)))
				visit(t, hs.URL, 300*time.Millisecond)
			}

			time.Sleep(time.Until(start.Add(tt.checkAt)))

			mx.Lock()
			srv.RLock()
			open := srv.chat["cid"] == first
			srv.RUnlock()
			mx.Unlock()

			if open != tt.wantOpen {
				t.Errorf("chat open = %v at %v, want %v", open, tt.checkAt, tt.wantOpen)
			}
		})
	}
}

// visit opens the chat tab and closes it after stay.
func visit(t *testing.T, url string, stay time.Duration) {
	t.Helper()

	conn, rsp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	_ = rsp.Body.Close()
	// chat info: the connection has joined the room
	if _, _, err = conn.ReadMessage(); err != nil {
		t.Fatalf("read chat info: %v", err)
	}
	// keep reading to answer pings
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	time.Sleep(stay)

	_ = conn.Close()
}
