package infobip

import (
	"net/http"

	"github.com/webitel/chat_manager/bot"
)

func (c *App) httpMediaClient() (client *http.Client) {
	client = c.media
	if client != nil {
		return // client
	}
	configure := *(http.DefaultClient) // shallowcopy
	transport := configure.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}

	if _, ok := transport.(*bot.TransportDump); !ok {
		transport = &bot.TransportDump{Transport: transport}
	}
	configure.Transport = transport
	client = &configure
	c.media = client
	return // client
}
