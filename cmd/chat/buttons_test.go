package chat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/micro/micro/v3/service/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pbbot "github.com/webitel/chat_manager/api/proto/bot"
	pbchat "github.com/webitel/chat_manager/api/proto/chat"
	pbmessages "github.com/webitel/chat_manager/api/proto/chat/messages"
	"github.com/webitel/chat_manager/app"
	pg "github.com/webitel/chat_manager/internal/repo/sqlx"
)

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestDropNonWebURLButtons(t *testing.T) {
	t.Run("drops non-web links from buttons and inline", func(t *testing.T) {
		msg := &pbchat.Message{
			Buttons: []*pbchat.Buttons{{Button: []*pbchat.Button{
				{Text: "bad", Type: "url", Url: "javascript:document.title='MARKER'"},
				{Text: "yes", Type: "reply", Code: "yes"},
			}}},
			Inline: []*pbchat.Buttons{{Button: []*pbchat.Button{
				{Text: "bad", Type: "url", Url: "data:text/html,x"},
			}}},
			NoInput: true,
		}
		dropNonWebURLButtons(discardLog(), msg, slog.String("channel_id", "chat-1"))
		require.Len(t, msg.GetButtons(), 1)
		require.Len(t, msg.GetButtons()[0].GetButton(), 1)
		assert.Equal(t, "yes", msg.GetButtons()[0].GetButton()[0].GetCode())
		assert.Nil(t, msg.GetInline())
		assert.True(t, msg.GetNoInput(), "reply buttons left: no input kept")
	})

	t.Run("no buttons left re-enables text input", func(t *testing.T) {
		msg := &pbchat.Message{
			Buttons: []*pbchat.Buttons{{Button: []*pbchat.Button{
				{Text: "bad", Type: "url", Url: "javascript:alert(1)"},
			}}},
			NoInput: true,
		}
		dropNonWebURLButtons(discardLog(), msg, slog.String("channel_id", "chat-1"))
		assert.Nil(t, msg.GetButtons())
		assert.False(t, msg.GetNoInput())
	})

	t.Run("web links untouched", func(t *testing.T) {
		msg := &pbchat.Message{
			Buttons: []*pbchat.Buttons{{Button: []*pbchat.Button{
				{Text: "site", Type: "url", Url: "https://example.com"},
			}}},
			NoInput: true,
		}
		dropNonWebURLButtons(discardLog(), msg, slog.String("channel_id", "chat-1"))
		require.Len(t, msg.GetButtons(), 1)
		assert.Equal(t, "https://example.com", msg.GetButtons()[0].GetButton()[0].GetUrl())
		assert.True(t, msg.GetNoInput())
	})

	t.Run("logs the schemes, not the links", func(t *testing.T) {
		var out bytes.Buffer

		msg := &pbchat.Message{
			Buttons: []*pbchat.Buttons{{Button: []*pbchat.Button{
				{Text: "bad", Type: "url", Url: "javascript:document.title='MARKER'"},
				{Text: "long", Type: "url", Url: strings.Repeat("a", 40) + ":x"},
			}}},
		}
		dropNonWebURLButtons(slog.New(slog.NewJSONHandler(&out, nil)), msg, slog.String("channel_id", "chat-1"))
		assert.Contains(t, out.String(), `"schemes":["javascript","`+strings.Repeat("a", 32)+`"]`)
		assert.Contains(t, out.String(), `"channel_id":"chat-1"`)
		assert.NotContains(t, out.String(), "MARKER")
	})

	t.Run("no buttons at all keeps no input as is", func(t *testing.T) {
		msg := &pbchat.Message{NoInput: true}
		dropNonWebURLButtons(discardLog(), msg, slog.String("channel_id", "chat-1"))
		assert.True(t, msg.GetNoInput())
	})
}

// sendMessageDB is an in-memory store for a single flow channel
// with no other members. NOT implemented pg.Repository methods panic.
type sendMessageDB struct {
	pg.Repository

	sender *app.Channel
	saved  []*pg.Message
}

func (db *sendMessageDB) GetSession(_ context.Context, chatID string) (*app.Session, error) {
	if chatID != db.sender.ID {
		return nil, errors.New("chat not found")
	}

	return &app.Session{Channel: db.sender}, nil
}

func (db *sendMessageDB) SaveMessage(_ context.Context, m *pg.Message) error {
	m.ID = int64(len(db.saved) + 1)
	db.saved = append(db.saved, m)

	return nil
}

func TestSendMessage_DropsNonWebURLButtons(t *testing.T) {
	const flowChatID = "00000000-0000-4000-8000-000000000001"

	db := &sendMessageDB{
		sender: &app.Channel{
			Chat: &app.Chat{
				ID:      flowChatID,
				Channel: "chatflow",
				Invite:  "00000000-0000-4000-8000-000000000002",
			},
			User:     &app.User{ID: 1, Channel: "chatflow"},
			DomainID: 1,
		},
	}

	srv := &chatService{repo: db, log: discardLog()}

	req := &pbchat.SendMessageRequest{
		ChannelId: flowChatID,
		Message: &pbchat.Message{
			Type: "text",
			Text: "qa-WTEL-11078 menu",
			Buttons: []*pbchat.Buttons{
				{Button: []*pbchat.Button{
					{Text: "bad", Type: "url", Url: "javascript:document.title='MARKER'"},
				}},
				{Button: []*pbchat.Button{
					{Text: "site", Type: "url", Url: "https://example.com/page"},
					{Text: "yes", Type: "reply", Code: "yes"},
				}},
			},
		},
	}

	var res pbchat.SendMessageResponse
	require.NoError(t, srv.SendMessage(context.Background(), req, &res))

	// sent to the channel members
	sent := res.GetMessage()
	require.Len(t, sent.GetButtons(), 1)
	row := sent.GetButtons()[0].GetButton()
	require.Len(t, row, 2)
	assert.Equal(t, "https://example.com/page", row[0].GetUrl())
	assert.Equal(t, "yes", row[1].GetCode())

	// saved to the history
	require.Len(t, db.saved, 1)
	saved := db.saved[0].Keyboard
	require.Len(t, saved.GetButtons(), 1)
	require.Len(t, saved.GetButtons()[0].GetRow(), 2)
	assert.Equal(t, "https://example.com/page",
		saved.GetButtons()[0].GetRow()[0].GetUrl())
}

// broadcastBots records messages sent by the bots service.
type broadcastBots struct {
	pbbot.BotsService

	sent []*pbchat.Message
}

func (b *broadcastBots) BroadcastMessage(
	_ context.Context, req *pbbot.BroadcastMessageRequest, _ ...client.CallOption,
) (*pbbot.BroadcastMessageResponse, error) {
	b.sent = append(b.sent, req.GetMessage())

	return &pbbot.BroadcastMessageResponse{}, nil
}

func TestBroadcast_DropsNonWebURLButtonsForUnsavedPeers(t *testing.T) {
	bots := &broadcastBots{}
	srv := &chatService{log: discardLog(), botClient: bots}

	req := &pbmessages.BroadcastMessageRequest{
		Message: &pbmessages.InputMessage{
			Text: "qa-WTEL-11078 broadcast",
			Keyboard: &pbmessages.InputKeyboard{Rows: []*pbmessages.InputButtonRow{
				{Buttons: []*pbmessages.InputButton{
					{Text: "bad", Type: "url", Url: "javascript:alert(1)"},
					{Text: "site", Type: "url", Url: "https://example.com"},
				}},
			}},
		},
		Peers: []*pbmessages.InputPeer{{Type: "gotd", Id: "380000000000", Via: "1"}},
	}

	var res pbmessages.BroadcastMessageResponse
	require.NoError(t, srv.executeBroadcast(context.Background(), nil, req, &res))
	assert.Empty(t, res.GetFailure())

	require.Len(t, bots.sent, 1)
	require.Len(t, bots.sent[0].GetButtons(), 1)
	row := bots.sent[0].GetButtons()[0].GetButton()
	require.Len(t, row, 1)
	assert.Equal(t, "https://example.com", row[0].GetUrl())
}
