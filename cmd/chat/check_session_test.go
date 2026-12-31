package chat

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pbchat "github.com/webitel/chat_manager/api/proto/chat"
	pg "github.com/webitel/chat_manager/internal/repo/sqlx"
)

// checkSessionDB serves one known client with its open channels.
// NOT implemented pg.Repository methods panic.
type checkSessionDB struct {
	pg.Repository
	client   *pg.Client
	channels []*pg.Channel
}

func (db *checkSessionDB) GetClientByExternalID(context.Context, string) (*pg.Client, error) {
	return db.client, nil
}

func (db *checkSessionDB) GetChannels(context.Context, *int64, *string, *string, *bool, *string, *bool) ([]*pg.Channel, error) {
	return append([]*pg.Channel(nil), db.channels...), nil
}

func TestCheckSession_PhoneNumberID(t *testing.T) {
	db := &checkSessionDB{
		client: &pg.Client{ID: 10, ExternalID: sql.NullString{String: "5215510453089", Valid: true}},
		channels: []*pg.Channel{
			{ID: "chat-a", Type: "whatsapp", Variables: pg.Metadata{"whatsapp.account": "number-a"}},
			{ID: "chat-b", Type: "whatsapp", Variables: pg.Metadata{"whatsapp.account": "number-b"}},
		},
	}
	srv := NewChatService(db, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil, nil, nil, nil)

	tests := []struct {
		name          string
		phoneNumberID string
		wantChat      string
		wantFound     bool
	}{
		{name: "chat on the number written to", phoneNumberID: "number-b", wantChat: "chat-b", wantFound: true},
		{name: "no chat on that number yet", phoneNumberID: "number-c", wantFound: false},
		{name: "single number gateway takes the first chat", phoneNumberID: "", wantChat: "chat-a", wantFound: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var res pbchat.CheckSessionResponse
			err := srv.CheckSession(context.Background(), &pbchat.CheckSessionRequest{
				ExternalId:    "5215510453089",
				ProfileId:     18,
				PhoneNumberId: tt.phoneNumberID,
			}, &res)
			require.NoError(t, err)

			assert.Equal(t, tt.wantFound, res.GetExists())
			assert.Equal(t, tt.wantChat, res.GetChannelId())
			assert.Equal(t, int64(10), res.GetClientId())
		})
	}
}
