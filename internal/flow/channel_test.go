package flow

import (
	"context"
	"log/slog"
	"testing"

	"github.com/micro/micro/v3/service/client"
	"github.com/micro/micro/v3/service/errors"

	chat "github.com/webitel/chat_manager/api/proto/chat"
	bot "github.com/webitel/chat_manager/api/proto/workflow"
	store "github.com/webitel/chat_manager/internal/repo/sqlx"
)

// fakeCache has no recvMessage token for the conversation.
type fakeCache struct {
	store.CacheRepository
}

func (fakeCache) ReadConfirmation(string) (string, error) { return "", nil }

func (fakeCache) DeleteConfirmation(string) error { return nil }

func (fakeCache) DeleteConversationNode(string) error { return nil }

// fakeFlow answers the message delivery with confirmErr.
type fakeFlow struct {
	bot.FlowChatServerService

	confirmErr error
	confirmed  int
	started    int
}

func (f *fakeFlow) ConfirmationMessage(context.Context, *bot.ConfirmationMessageRequest, ...client.CallOption) (*bot.ConfirmationMessageResponse, error) {
	f.confirmed++

	return nil, f.confirmErr
}

func (f *fakeFlow) Start(context.Context, *bot.StartRequest, ...client.CallOption) (*bot.StartResponse, error) {
	f.started++

	return &bot.StartResponse{}, nil
}

func TestChannelSendIdle(t *testing.T) {
	tests := []struct {
		name      string
		flowErr   error
		wantStart int
	}{
		{name: "flow lost the conversation", flowErr: errors.New(errnoSessionNotFound, "not found", 404), wantStart: 1},
		{name: "flow runs the conversation", flowErr: errors.New(errConfirmationNotFound, "Not found", 404), wantStart: 0},
		{name: "flow unavailable", flowErr: errors.InternalServerError("go.micro.client", "service workflow: not found"), wantStart: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := &fakeFlow{confirmErr: tt.flowErr}
			c := NewChannel(slog.New(slog.DiscardHandler), fakeCache{}, agent)
			c.Chat.ConversationID = "conv-1"

			if err := c.Send(&chat.Message{Id: 1, Type: "text", Text: "hi"}); err != nil {
				t.Fatalf("Send() error = %v", err)
			}

			if agent.confirmed != 1 {
				t.Errorf("flow asked %d times, want 1", agent.confirmed)
			}

			if agent.started != tt.wantStart {
				t.Errorf("flow started %d times, want %d", agent.started, tt.wantStart)
			}
		})
	}
}
