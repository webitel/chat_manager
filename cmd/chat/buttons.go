package chat

import (
	"log/slog"

	pbchat "github.com/webitel/chat_manager/api/proto/chat"
	"github.com/webitel/chat_manager/internal/keyboard"
)

// dropNonWebURLButtons removes the message button links that lead anywhere
// but an http(s) URL, so no channel client gets a link of another scheme
// (e.g. javascript:), whatever the sender (flow schema, API) put in it.
// It must run before the message is saved or sent to any channel.
func dropNonWebURLButtons(log *slog.Logger, message *pbchat.Message, logAttrs ...any) {
	var buttons, inline []string

	message.Buttons, buttons = keyboard.DropNonWebURLs(message.GetButtons())
	message.Inline, inline = keyboard.DropNonWebURLs(message.GetInline())

	if len(buttons)+len(inline) == 0 {
		return
	}

	if len(message.GetButtons()) == 0 && len(message.GetInline()) == 0 {
		// no buttons left to answer with: keep the text input
		message.NoInput = false
	}

	// schemes only: a link may carry personal data or credentials
	schemes := make([]string, 0, len(buttons)+len(inline))
	for _, scheme := range append(buttons, inline...) {
		const maxLen = 32
		if len(scheme) > maxLen {
			scheme = scheme[:maxLen]
		}

		schemes = append(schemes, scheme)
	}

	log.Warn("chat: message button links with a non-http(s) url dropped",
		append(logAttrs, slog.Any("schemes", schemes))...,
	)
}
