package vk

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/micro/micro/v3/service/client"

	pbbot "github.com/webitel/chat_manager/api/proto/bot"
	pbchat "github.com/webitel/chat_manager/api/proto/chat"
	"github.com/webitel/chat_manager/app"
	"github.com/webitel/chat_manager/bot"
)

func TestVKBot_WebHookParallelSenders(t *testing.T) {
	const senders = 100

	srv, api, _ := newTestBot(t)

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
	)

	for id := 1; id <= senders; id++ {
		wg.Go(func() {
			<-start

			if code := sendMessageNew(srv, id, id); code != http.StatusOK {
				t.Errorf("from_id %d: status = %d, want %d", id, code, http.StatusOK)
			}
		})
	}

	close(start)
	wg.Wait()

	for id := 1; id <= senders; id++ {
		if n := api.lookups(id); n != 1 {
			t.Errorf("from_id %d: users.get calls = %d, want 1", id, n)
		}
	}
}

func TestVKBot_WebHookContactCache(t *testing.T) {
	const (
		user      = 7
		groupChat = 2000000001
	)

	srv, api, chats := newTestBot(t)

	// twice to the group chat, then to the bot directly
	for _, peer := range []int{groupChat, groupChat, user} {
		if code := sendMessageNew(srv, user, peer); code != http.StatusOK {
			t.Fatalf("peer_id %d: status = %d, want %d", peer, code, http.StatusOK)
		}
	}

	if n := api.lookups(user); n != 1 {
		t.Errorf("users.get calls = %d, want 1", n)
	}

	// each chat must keep its own external ID, though the profile is shared
	want := fmt.Sprint([]string{"2000000001", "7"})
	if got := fmt.Sprint(chats.externalIDs); got != want {
		t.Errorf("looked up chats = %v, want %v", got, want)
	}
}

func newTestBot(t *testing.T) (*VKBot, *fakeVK, *fakeChats) {
	t.Helper()

	chats := new(fakeChats)
	srv := bot.NewService(fakeStore{}, slog.New(slog.DiscardHandler), chats, nil, nil)

	gate, err := srv.Gateway(context.Background(), 0, "/vk")
	if err != nil {
		t.Fatalf("Gateway() error = %v", err)
	}

	api := &fakeVK{users: make(map[string]int)}
	vkBot := gate.External.(*VKBot)
	vkBot.BotApi.Client = &http.Client{Transport: api}
	vkBot.BotApi.Limit = 0 // no rate limit

	return vkBot, api, chats
}

// sendMessageNew delivers an empty message, so it only locates the chat.
func sendMessageNew(srv *VKBot, from, peer int) int {
	body := fmt.Sprintf(`{"type":"message_new","object":{"message":{"from_id":%d,"peer_id":%d}}}`, from, peer)
	rsp := httptest.NewRecorder()
	srv.WebHook(rsp, httptest.NewRequest(http.MethodPost, "/vk", strings.NewReader(body)))

	return rsp.Code
}

// fakeVK is the VK API; counts users.get calls per user.
type fakeVK struct {
	mu    sync.Mutex
	users map[string]int
}

func (f *fakeVK) lookups(id int) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.users[fmt.Sprint(id)]
}

func (f *fakeVK) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `{"response":1}`

	if strings.HasSuffix(req.URL.Path, "users.get") {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}

		form, err := url.ParseQuery(string(data))
		if err != nil {
			return nil, err
		}

		id := form.Get("user_ids")

		f.mu.Lock()
		f.users[id]++
		f.mu.Unlock()

		body = fmt.Sprintf(`{"response":[{"id":%s,"first_name":"User","last_name":"%s"}]}`, id, id)
	}

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// fakeChats is the chat service; every chat is new.
type fakeChats struct {
	pbchat.ChatService

	mu          sync.Mutex
	externalIDs []string
}

func (f *fakeChats) CheckSession(_ context.Context, req *pbchat.CheckSessionRequest, _ ...client.CallOption) (*pbchat.CheckSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.externalIDs = append(f.externalIDs, req.GetExternalId())

	return &pbchat.CheckSessionResponse{ClientId: int64(len(f.externalIDs))}, nil
}

// fakeStore holds the only VK bot.
type fakeStore struct {
	bot.Store
}

func (fakeStore) Search(*app.SearchOptions) ([]*bot.Bot, error) {
	return []*bot.Bot{{
		Id:       1,
		Dc:       &pbbot.Refer{Id: 1},
		Uri:      "/vk",
		Name:     "vk",
		Flow:     &pbbot.Refer{Id: 1},
		Enabled:  true,
		Provider: provider,
		Metadata: map[string]string{"group_id": "1", "token": "token", "confirmation_code": "code"},
	}}, nil
}
