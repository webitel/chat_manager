package webchat

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	pb "github.com/webitel/chat_manager/api/proto/bot"
	"github.com/webitel/chat_manager/bot"
)

func TestWebChat_LeaveTimeout(t *testing.T) {
	const (
		readTimeout = 300 * time.Second // ping every 270s
		leaveAt     = 260 * time.Second // just before the first ping
	)

	tests := []struct {
		name     string
		returnAt time.Duration // 0: the visitor does not come back; else stays 100s more
		checkAt  time.Duration
		wantOpen bool
	}{
		{name: "open within read timeout after leave", checkAt: leaveAt + readTimeout - time.Second, wantOpen: true},
		{name: "closed after read timeout since leave", checkAt: leaveAt + readTimeout + time.Second, wantOpen: false},
		{name: "open after return in time and leave again", returnAt: 400 * time.Second, checkAt: 500*time.Second + readTimeout - time.Second, wantOpen: true},
		{name: "closed after read timeout since the second leave", returnAt: 400 * time.Second, checkAt: 500*time.Second + readTimeout + time.Second, wantOpen: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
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
				var first *webChat

				hs := &http.Server{Handler: http.HandlerFunc(func(rsp http.ResponseWriter, req *http.Request) {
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
						if first == nil {
							first = room
						}
					}

					srv.join(room, conn)
				})}
				lis := newPipeListener()

				go func() { _ = hs.Serve(lis) }()

				defer hs.Close()

				dialer := &websocket.Dialer{NetDialContext: lis.DialContext}
				start := time.Now()

				visit(t, dialer, leaveAt)

				if tt.returnAt > 0 {
					time.Sleep(time.Until(start.Add(tt.returnAt)))
					visit(t, dialer, 100*time.Second)
				}

				time.Sleep(time.Until(start.Add(tt.checkAt)))
				synctest.Wait()

				srv.RLock()
				open := first != nil && srv.chat["cid"] == first
				srv.RUnlock()

				if open != tt.wantOpen {
					t.Errorf("chat open = %v at %v, want %v", open, tt.checkAt, tt.wantOpen)
				}
				// let the open chat time out, so the bubble ends
				time.Sleep(readTimeout)
				synctest.Wait()
			})
		})
	}
}

// visit opens the chat tab and closes it after stay.
func visit(t *testing.T, dialer *websocket.Dialer, stay time.Duration) {
	t.Helper()

	conn, rsp, err := dialer.Dial("ws://webchat/", nil)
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

// pipeListener serves in-memory connections, so the server runs on the synctest clock.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()

	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })

	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }
