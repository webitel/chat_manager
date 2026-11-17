package webchat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	errs "github.com/micro/micro/v3/service/errors"
	"github.com/pkg/errors"
	"google.golang.org/protobuf/proto"

	"github.com/gorilla/websocket"
	chat "github.com/webitel/chat_manager/api/proto/chat"
	"github.com/webitel/chat_manager/bot"
)

// webChat room with external client
// posibly with multiple peer connections

type CaptchaHandler interface {
	HandleCaptcha(rsp http.ResponseWriter, req *http.Request)
	Enabled() bool
}

type webChat struct {
	// Chat Service (internal) connection
	Bot *WebChatBot
	// Chat Channel (external) definition
	*bot.Channel
	// This chat opened connections (different tabs)
	conn   []*websocket.Conn
	closed bool
	// Buffered channel for sync write operations.
	// Never closed: readPump(s) and notifications may still send to it.
	send chan func()  // [sync] write(!)
	wbuf bytes.Buffer // codec write buffer: size = Bot.options.WriteBufferSize
	// Closed by stop() when the bot shuts down.
	done     chan struct{}
	stopOnce sync.Once
	// Chat history: messages
	msgi map[int64]int   // index[msg.id]
	msgs []*chat.Message // ordinal

	// Media files uploaded by this chat's external client.
	// The client may only send files from this set.
	filesMx sync.Mutex
	files   map[int64]*chat.File // index[file.id]
}

// rememberFile registers media, uploaded by this chat's external client,
// so it may be referenced by the client's file message later.
func (c *webChat) rememberFile(media *chat.File) {
	if media.GetId() == 0 {
		return
	}
	c.filesMx.Lock()
	defer c.filesMx.Unlock()
	if c.files == nil {
		c.files = make(map[int64]*chat.File)
	}
	c.files[media.Id] = proto.Clone(media).(*chat.File)
}

// uploadedFile returns a copy of the media file with the given id,
// uploaded by this chat's external client, or nil if there is no such.
func (c *webChat) uploadedFile(id int64) *chat.File {
	c.filesMx.Lock()
	defer c.filesMx.Unlock()

	media, ok := c.files[id]
	if !ok {
		return nil
	}

	return proto.Clone(media).(*chat.File)
}

var errFileNotUploaded = errs.Forbidden(
	"chat.web.media.not_uploaded",
	"webchat: send: file must be uploaded within this chat first",
)

// sanitizeMessage resets client-controlled fields of the message
// that the chat service trusts. The file is accepted only by ID of the
// media uploaded within this chat; client's URL, MIME and name are ignored.
// Otherwise the client could get a download link to any file in the domain
// by its ID, or make the storage service fetch an arbitrary URL.
func (c *webChat) sanitizeMessage(msg *chat.Message) error {
	msg.ForwardFromChatId = ""
	msg.ForwardFromMessageId = 0
	msg.ForwardFromVariables = nil

	if msg.File == nil {
		return nil
	}

	media := c.uploadedFile(msg.File.GetId())
	if media == nil {
		return errFileNotUploaded
	}

	msg.File = media

	return nil
}

// stop asks writePump to drop all connections, keeping the chat open.
func (c *webChat) stop() {
	c.stopOnce.Do(func() { close(c.done) })
}

// post queues fn to writePump; false if the room is stopped.
func (c *webChat) post(fn func()) bool {
	select {
	case c.send <- fn:
		return true
	case <-c.done:
		return false
	}
}

// save given *chat.Message m to this *webChat c local history store
func (c *webChat) pushMessage(m *chat.Message) {
	if m.Id == 0 {
		// NOTE: This is the service message !
		return
	}

	if i, ok := c.msgi[m.Id]; ok {
		c.msgs[i] = m
		return // edited
	}
	c.msgi[m.Id] = len(c.msgs)
	c.msgs = append(c.msgs, m)
	return
}

type originPattern interface {
	match(origin string) bool
}

type originAny bool

func (pttn originAny) match(origin string) bool {
	return (bool)(pttn)
}

type originString string

func (pttn originString) match(origin string) bool {
	return (string)(pttn) == (origin)
}

type originWildcard [2]string

func (pttn originWildcard) match(origin string) bool {
	prefix, suffix := pttn[0], pttn[1]
	return len(origin) >= len(prefix)+len(suffix) &&
		strings.HasPrefix(origin, prefix) &&
		strings.HasSuffix(origin, suffix)
}

// WebChatBot gateway provider
type WebChatBot struct {
	// Service Gateway
	*bot.Gateway

	Captcha CaptchaHandler
	// Websocket configuration options
	Websocket websocket.Upgrader
	// ReadTimeout duration allowed to wait for
	// incoming message from peer connection.
	// Also used to send periodical PINGs
	// to keep-alive peer connection.
	ReadTimeout time.Duration
	// WriteTimeout duration allowed to write
	// a single frame/message to the peer connection
	WriteTimeout time.Duration
	// MessageSizeMax allowed from/for peer connection.
	// JSON-encoded single frame/message MAX size.
	MessageMaxSize int64
	// MediaMaxSize allows the maximum file size to upload.
	MediaMaxSize int64
	// Unexported: runtime chat(s) store
	*sync.RWMutex
	chat map[string]*webChat
}

// New initialize new agent.Profile service provider
func New(agent *bot.Gateway, state bot.Provider) (bot.Provider, error) {
	// panic("not mplemented")
	svhost := &WebChatBot{
		Gateway: agent,
		// Setup: defaults ...
		Websocket: websocket.Upgrader{
			HandshakeTimeout: 10 * time.Second,
			ReadBufferSize:   4096,
			WriteBufferSize:  4096,
			WriteBufferPool: &sync.Pool{
				New: func() interface{} {
					return nil
				},
			},
			Subprotocols:      nil,
			EnableCompression: false,
			Error: func(rsp http.ResponseWriter, req *http.Request, code int, err error) {
				// panic("not implemented")
				if err == nil {
					err = errors.New(http.StatusText(code))
				}
				rsp.Header().Set("Sec-Websocket-Version", "13")
				http.Error(rsp, err.Error() /*http.StatusText(code)*/, code) // err.Error(), code)

				if err == nil {
					agent.Log.Error(http.StatusText(code),
						slog.Int("code", code),
						slog.String("peer", webChatRemoteIP(req)),
					)
				} else {
					agent.Log.Error(http.StatusText(code),
						slog.Int("code", code),
						slog.Any("error", err),
						slog.String("peer", webChatRemoteIP(req)),
					)
				}
			},
		},
		ReadTimeout:    time.Second * 30, // 30s (PING)
		WriteTimeout:   time.Second * 10, // 10s
		MessageMaxSize: (4 << 10),        // 4096 (bytes)
		MediaMaxSize:   (10 << 20),       // 10 Mb.
		// // runtime chat store
		// chat: make(map[string]*webChat, 4096), // (slots)
	}

	opts := &svhost.Websocket
	profile := agent.GetMetadata()
	// config := agent.Profile
	// profile := config.GetProfile()

	// Parse and validate message templates
	var err error
	agent.Template = bot.NewTemplate(provider)
	// // Populate messenger-specific markdown-escape helper funcs
	// agent.Template.Root().Funcs(
	// 	markdown.TemplateFuncs,
	// )
	// Parse message templates
	if err = agent.Template.FromProto(
		agent.Bot.GetUpdates(),
	); err == nil {
		// Quick tests ! <nil> means default (well-known) test cases
		err = agent.Template.Test(nil)
	}
	if err != nil {
		return nil, errs.BadRequest(
			"chat.bot.webchat.updates.invalid",
			"%s", err.Error(),
		)
	}

	if s := profile["handshake_timeout"]; s != "" {
		tout, err := time.ParseDuration(s)
		if err != nil {
			return nil, errors.Wrap(err, "[handshake_timeout]: %s invalid duration string")
		}
		if tout > 0 {
			// Check: MIN
			if tout < time.Second {
				tout = time.Second
			}
			// Check: MAX
			if tout > time.Minute {
				tout = time.Minute
			}
			// SET
			opts.HandshakeTimeout = tout

		} else {
			// FIXME: assume no timeout
		}
	}

	if s := profile["message_max_size"]; s != "" {
		size, err := strconv.Atoi(s)
		if err != nil {
			return nil, errors.Wrap(err, "[message_max_size]: %s invalid integer value")
		}
		if size > 0 {
			const (
				sizeMin = 1 << 10      // 1K
				sizeMax = sizeMin << 3 // 8K
			)
			// Check: MIN
			if size < sizeMin {
				size = sizeMin
			}
			// Check: MAX
			if size > sizeMax {
				size = sizeMax
			}
			// SET
			svhost.MessageMaxSize = int64(size)
			opts.ReadBufferSize = size
			opts.WriteBufferSize = size

		} else {
			// FIXME: assume no PING
		}
	}

	if s := profile["media_max_size"]; s != "" {
		size, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, errors.Wrap(err, "[media_max_size]: %s invalid integer value")
		}
		if size > 0 {
			// const (
			// 	sizeMin = 1 << 10 // 1K
			// 	sizeMax = sizeMin << 3 // 8K
			// )
			// // Check: MIN
			// if size < sizeMin {
			// 	size = sizeMin
			// }
			// // Check: MAX
			// if size > sizeMax {
			// 	size = sizeMax
			// }
			// SET
			svhost.MediaMaxSize = int64(size)

		} else {
			// FIXME: default ! 10 Mb.
		}
	}

	if s := profile["write_timeout"]; s != "" {
		tout, err := time.ParseDuration(s)
		if err != nil {
			return nil, errors.Wrap(err, "[write_timeout]: %s invalid duration string")
		}
		if tout > 0 {
			const (
				tmin = time.Second // 1s
				tmax = time.Minute // 1m
			)
			// Check: MIN
			if tout < tmin {
				tout = tmin
			}
			// Check: MAX
			if tout > tmax {
				tout = tmax
			}
			// SET
			svhost.WriteTimeout = tout

		} else {
			// FIXME: assume no PING
		}
	}

	if s := profile["read_timeout"]; s != "" {
		tout, err := time.ParseDuration(s)
		if err != nil {
			return nil, errors.Wrap(err, "[read_timeout]: %s invalid duration string")
		}
		if tout > 0 {
			const (
				tmin = time.Second * 10 // 10s
				tmax = time.Minute * 10 // 10m
			)
			// Check: MIN
			if tout < tmin {
				tout = tmin
			}
			// Check: MAX
			if tout > tmax {
				tout = tmax
			}
			// SET
			svhost.ReadTimeout = tout

		} else {
			// FIXME: assume no PING
		}
	}

	if s, ok := profile["captcha"]; ok && s != "" {
		svhost.Captcha, err = NewRecaptchaHandler(s)
		if err != nil {
			return nil, errors.Wrap(err, "[captcha_creation]: %s")
		}
	}

	// AllowOrigins is a list of origins a cross-domain request can be executed from.
	// If the special "*" value is present in the list, all origins will be allowed.
	// An origin may contain a wildcard (*) to replace 0 or more characters
	// (i.e.: http://*.domain.com). Usage of wildcards implies a small performance penalty.
	// Only one wildcard can be used per origin.
	allowOrigin := profile["allow_origin"]
	allowOrigins := strings.Split(allowOrigin, ",")
	allowedOrigins := make([]originPattern, 0, len(allowOrigins))
	for _, origin := range allowOrigins {
		// Normalize
		origin = strings.ToLower(strings.TrimSpace(origin))
		if origin == "*" {
			// If "*" is present in the list, turn the whole list into a match all
			allowedOrigins = append(allowedOrigins[:0], originAny(true))
			break
		} else if i := strings.IndexByte(origin, '*'); i >= 0 {
			// Split the origin in two: start and end string without the *
			allowedOrigins = append(allowedOrigins, originWildcard{origin[0:i], origin[i+1:]})
		} else if origin != "" {
			allowedOrigins = append(allowedOrigins, originString(origin))
		}
	}
	opts.CheckOrigin = func(req *http.Request) bool {
		origin := req.Header.Get(hdrOrigin)
		origin = strings.ToLower(origin)
		for _, allowedOrigin := range allowedOrigins {
			if allowedOrigin.match(origin) {
				return true
			}
		}
		return false
	}

	if state, ok := state.(*WebChatBot); ok && state != nil {
		svhost.RWMutex = state.RWMutex
		svhost.chat = state.chat
	} else {
		svhost.RWMutex = new(sync.RWMutex)
		svhost.chat = make(map[string]*webChat, 4096)
	}

	// go bot.runtime(context.Background())

	return svhost, nil
}

const (
	// Canonical WebChat Provider name
	provider = "webchat"
)

func (*WebChatBot) String() string {
	return provider
}

// Register webhook callback URI
func (*WebChatBot) Register(ctx context.Context, uri string) error {
	return nil
}

// Deregister webhook callback URI
func (*WebChatBot) Deregister(ctx context.Context) error {
	return nil
}

// SendNotify implements Sender interface.
// channel := notify.Chat
// contact := notify.User
func (c *WebChatBot) SendNotify(ctx context.Context, notify *bot.Update) error {
	// panic("not mplemented")

	var (
		channel = notify.Chat // recepient
		message = notify.Message
	)

	closed := message.Type == "closed"

	c.RLock() // +R
	room := c.chat[channel.ChatID]
	c.RUnlock() // -R

	if room == nil {
		if closed {
			return nil
		}
		defer channel.Close()
		c.Log.Error("CHAT: Channel NOT connected; Force .Close(!)",
			slog.String("chat-id", channel.ChatID),
		)
		return errors.New("chat: no channel connection")
	}

	switch message.Type {
	// general
	case "text":
	case "file":
	// updates
	case "left":
		peer := message.LeftChatMember
		updates := c.Gateway.Template
		text, err := updates.MessageText("left", peer)
		if err != nil {
			c.Gateway.Log.Error("webchat.onLeftMember",
				slog.Any("error", err),
				slog.String("update", message.Type),
			)
		}
		// Template for update specified ?
		if text == "" {
			// IGNORE: message text is missing
			return nil
		}
		// Send Text
		message.Type = "text"
		message.Text = text

	case "joined":
		peer := message.NewChatMembers[0]
		updates := c.Gateway.Template
		text, err := updates.MessageText("join", peer)
		if err != nil {
			c.Gateway.Log.Error("webchat.onChatMember",
				slog.Any("error", err),
				slog.String("update", message.Type),
			)
		}
		// Template for update specified ?
		if text == "" {
			// IGNORE: message text is missing
			return nil
		}
		// format new message to the engine for saving it in the DB as operator message [WTEL-4695]
		messageToSave := &chat.Message{
			Type:      "text",
			Text:      text,
			CreatedAt: time.Now().UnixMilli(),
			From:      peer,
		}
		if channel != nil && channel.ChannelID != "" {
			_, err = c.Gateway.Internal.Client.SendServiceMessage(ctx, &chat.SendServiceMessageRequest{Message: messageToSave, ChatId: channel.ChannelID})
			if err != nil {
				return err
			}
			return nil
		}
		// Send Text
		message.Type = "text"
		message.Text = text

	case "closed":
		// finaly: close underlying [w]eb[s]ocket connection
		defer func() {
			// // c.Lock()   // +RW
			// // delete(c.chat, chat.ChatID)
			// // c.Unlock() // -RW
			// close(room.send)
			room.post(func() {
				for i := len(room.conn) - 1; i >= 0; i-- {
					conn := room.conn[i]
					_ = conn.SetWriteDeadline(
						time.Now().Add(c.WriteTimeout),
					)
					err := conn.WriteMessage(
						websocket.CloseMessage, // []byte{},
						websocket.FormatCloseMessage(
							websocket.CloseNormalClosure,
							"BYE",
						),
					)
					if err != nil {
						c.Log.Error("WS.Close(!)",
							slog.Any("error", err),
							slog.String("conn", conn.RemoteAddr().String()),
						)
					} else {
						c.Log.Debug("WS.Close(!)",
							slog.String("conn", conn.RemoteAddr().String()),
						)
					}
					conn.Close()
				}
				room.conn = room.conn[:0]
				room.closed = true
			})
		}()

		updates := c.Gateway.Template
		text, err := updates.MessageText("close", nil)
		if err != nil {
			c.Gateway.Log.Error("webchat.onChatClose",
				slog.Any("error", err),
				slog.String("update", message.Type),
			)
		}
		// Template for update specified ?
		if text == "" {
			// IGNORE: message text is missing
			return nil
		}
		// Send Text
		message.Type = "text"
		message.Text = text

	default:
		c.Gateway.Log.Warn("webchat.doSendMessage",
			slog.String("error", "message.type: unknown"),
		)
		return nil // IGNORE
	}

	update := webChatResponse{
		Message: message,
	}

	room.post(func() {
		room.pushMessage(message)
		room.broadcast(update)
	})

	return nil // err
}

var (
	hdrHost      = http.CanonicalHeaderKey("Host")
	hdrOrigin    = http.CanonicalHeaderKey("Origin")
	hdrSetCookie = http.CanonicalHeaderKey("Set-Cookie")

	hdrForwardedProto = http.CanonicalHeaderKey("X-Forwarded-Proto") // $scheme;
	hdrForwardedFor   = http.CanonicalHeaderKey("X-Forwarded-For")   // $proxy_add_x_forwarded_for;
	hdrRealIP         = http.CanonicalHeaderKey("X-Real-IP")
)

// reports whether given req transport protocol is secured (TLS)
func httpIsSecure(req *http.Request) bool {

	const httpSecure = "https"

	fwdProto := req.Header.Get(hdrForwardedProto)
	if fwdProto = strings.TrimSpace(fwdProto); fwdProto != "" {
		return strings.ToLower(fwdProto) == httpSecure
	}

	return strings.ToLower(req.URL.Scheme) == httpSecure
}

// returns given req originator's IP address
func webChatRemoteIP(req *http.Request) string {

	// X-Forwarded-For: <client>, <proxy1>, <proxy2>
	fwdFor := req.Header.Get(hdrForwardedFor)
	if fwdFor = strings.TrimSpace(fwdFor); fwdFor != "" {
		if comma := strings.IndexByte(fwdFor, ','); comma > 3 {
			return strings.TrimSpace(fwdFor[:comma])
		} // else { // malformed ! }
	}

	// X-Real-IP: <client>
	realIP := req.Header.Get(hdrRealIP)
	if realIP = strings.TrimSpace(realIP); realIP != "" {
		return realIP
	}

	if hostIP, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
		return hostIP
	}

	return ""
}

// returns given req remote device(+client) unique identification
func webChatDeviceID(req *http.Request) (id string, ok bool) {

	cookie, err := req.Cookie("cid")

	var deviceID string // end-user IDentifier
	if err != nil && err != http.ErrNoCookie {
		// Cookie parse error !
		// c.Log.Err(err)

	} else if cookie != nil {
		// GET device unique chat IDentifier
		deviceID = cookie.Value
	}

	if deviceID != "" {
		// DETECTED
		return deviceID, true
	}

	return deviceID, false
}

func generateRandomString(length int) string { // (string, error) {
	buf := make([]byte, int(math.Ceil(float64(length)/2)))
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		// return "", err
		panic(err)
	}
	// base64.RawURLEncoding.EncodeToString()
	text := hex.EncodeToString(buf)
	return text[:length]
}

// const letterBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// func generateRandomString(n int) string {
//     b := make([]byte, n)
//     for i := range b {
//         b[i] = letterBytes[rand.Intn(len(letterBytes))]
//     }
//     return string(b)
// }

// Close bot and ALL it's running session(s) ...
func (c *WebChatBot) Close() error {

	c.Lock() // +RW
	for _, room := range c.chat {
		room.stop()
	}
	c.Unlock() // -RW

	return nil
}

var cookieNeverExp = time.Date(2038, time.January, 19, 03, 14, 8, 000000000, time.UTC) // 2147483648 (2^31)

func respondError(rsp http.ResponseWriter, err error) {

	re := errs.FromError(err)
	if re.Code == 0 {
		// Default: (500) Internal Server Error
		re.Code = http.StatusInternalServerError
	}
	respondJson(rsp, re, int(re.Code))
}

func respondJson(rsp http.ResponseWriter, res interface{}, code int) {

	if code == 0 {
		code = http.StatusOK
	}

	rsp.Header().Set("Pragma", "no-cache")
	rsp.Header().Set("Content-Type", "application/json; chatset=utf-8")
	rsp.WriteHeader(code)

	enc := json.NewEncoder(rsp)
	enc.SetEscapeHTML(false)

	_ = enc.Encode(res)
}

func (c *WebChatBot) mediaMaxSizeLimit() (sizeMax int64) {
	sizeMax = c.MediaMaxSize
	return
}

type limitedReader struct {
	N int64
	R io.Reader
}

var errMediaTooLarge = &errs.Error{
	Id:     "chat.web.media.too_large",
	Detail: "webchat: media file too large",
	Code:   http.StatusRequestEntityTooLarge, // 413
	Status: "Media File Too Large",
}

func (c *limitedReader) Read(b []byte) (n int, err error) {
	if c.N >= 0 {
		if int64(len(b)) > c.N+1 {
			b = b[0 : c.N+1]
		}
		n, err = c.R.Read(b)
		c.N -= int64(n)
	}
	if c.N < 0 {
		return 0, errMediaTooLarge
	}
	return // n, err
}

func (c *WebChatBot) uploadMediaFile(sender *bot.Channel, media *chat.File, content io.Reader) (*chat.File, error) {
	var randomId [16]byte
	_, _ = rand.Read(randomId[:])
	filename := fmt.Sprintf("%x", randomId[:])
	media.Name = strings.TrimSpace(media.Name)
	if media.Name != "" {
		filename += "_" + media.Name
	}
	// Drop client's MIME parameters, e.g. "; source=...",
	// which selects the storage source of the file by ID.
	if mediaType, _, err := mime.ParseMediaType(media.Mime); err == nil {
		media.Mime = mediaType
	}
	metadata, err := c.Gateway.UploadFile(context.TODO(), 4096, media.Mime, media.GetName(), sender.ChannelID, content)
	if err != nil {
		return nil, err
	}
	media.Id = metadata.Id
	media.Url = metadata.Url
	media.Size = metadata.Size
	media.Malware = metadata.Malware

	return media, nil
}

func (c *WebChatBot) uploadMultiMedia(rsp http.ResponseWriter, req *http.Request) {

	defer req.Body.Close()

	cookie, err := req.Cookie("cid")
	if err != nil || cookie.Value == "" {
		// http.Error(rsp, "(401) Unauthorized", http.StatusUnauthorized)
		respondError(rsp, errs.Unauthorized(
			"chat.web.client.unauthorized",
			"webchat: unauthorized; please /start new chat first",
		))
		return // 401 Unauthorized (!)
	}

	deviceID := cookie.Value
	// TODO: Find active room with User's (Device) cID
	c.RWMutex.RLock() // +R
	room, _ := c.chat[deviceID]
	c.RWMutex.RUnlock() // -R

	if room == nil {
		// NOTE: You need to /start webchat first
		// to be able to upload media file(s) ...
		// http.Error(rsp, "(401) Unauthorized", http.StatusUnauthorized)
		respondError(rsp, errs.Unauthorized(
			"chat.web.client.unauthorized",
			"webchat: unauthorized; please /start new chat first",
		))
		return // 401 Unauthorized (!)
	}

	sender := room.Channel

	// TODO: RESTRICT MEDIA SIZE !
	// req.ParseMultipartForm()

	multiMedia := make([]*chat.File, 0)

	mediaMaxSize := c.mediaMaxSizeLimit()
	contentType := req.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)

	if err != nil {
		// Invalid Content's Media Type !
		// http.Error(rsp, "(400) Bad Request\n"+ err.Error(), http.StatusBadRequest)
		respondError(rsp, errs.BadRequest(
			"chat.web.media.type.invalid",
			"webchat: media type is invalid; %s",
			err,
		))
		return // (400) Bad Request (!)
	}

	if strings.HasPrefix(mediaType, "multipart/form-data") {
		content := multipart.NewReader(req.Body, params["boundary"])
		var (
			file limitedReader
			part *multipart.Part
		)

		for {

			part, err = content.NextPart()

			if err == io.EOF {
				err = nil
				break // There are NO more parts !
			}

			if err != nil {
				// panic(err)
				break // fixme
			}

			// file := &model.JobUploadFile{}
			// file.Name = model.NewId() + "_" + part.FileName()
			// file.MimeType = part.Header.Get("Content-Type")
			// file.DomainId = c.Session.DomainId
			// file.Uuid = c.Params.Id

			media := &chat.File{
				Id:   0,
				Url:  "",
				Name: part.FileName(),
				Mime: part.Header.Get("Content-Type"),
				Size: 0,
			}

			file.R = part         // Content
			file.N = mediaMaxSize // Size Limit (!)

			media, err = c.uploadMediaFile(
				sender, media, &file,
			)

			_ = part.Close() // Ensure Close(!)

			if err != nil {
				break
			}

			multiMedia = append(multiMedia, media)
		}

	} else {

		filename := req.URL.Query().Get("filename")

		media := &chat.File{
			Id:   0,
			Url:  "",
			Name: filename,
			Mime: mediaType,
			Size: req.ContentLength,
		}

		if mediaMaxSize < media.Size {
			// http.Error(rsp, "media: file too large", http.StatusBadRequest)
			respondError(rsp, errMediaTooLarge)
			return // (400) Bad Request (!)
		}

		media, err = c.uploadMediaFile(sender, media, req.Body)

		if err != nil {
			// break
		} else {
			multiMedia = append(multiMedia, media)
		}

		// file := &model.JobUploadFile{}
		// file.Name = model.NewId() + "_" + r.URL.Query().Get("name")
		// file.MimeType = r.Header.Get("Content-Type")
		// file.DomainId = c.Session.DomainId
		// file.Uuid = c.Params.Id

		// // TODO PERMISSION
		// if err := c.App.SyncUpload(r.Body, file); err != nil {
		// 	c.Err = err
		// 	return
		// }

		// sig, _ := c.App.GeneratePreSignetResourceSignature(model.AnyFileRouteName, "download", file.Id, file.DomainId)
		// files = append(files, &fileResponse{
		// 	Id:        file.Id,
		// 	Name:      file.Name,
		// 	Size:      file.Size,
		// 	MimeType:  file.MimeType,
		// 	SharedUrl: sig,
		// })
	}

	if err != nil {
		// http.Error(rsp, err.Error(), http.StatusBadRequest)
		respondError(rsp, err)
		return
	}

	for _, media := range multiMedia {
		room.rememberFile(media)
	}

	respondJson(rsp, multiMedia, http.StatusOK)
}

// setCORSHeaders allows the cross-origin request from the origin, with credentials
func setCORSHeaders(h http.Header, origin string) {
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Allow-Methods", "OPTIONS, GET, POST")
	h.Set("Access-Control-Allow-Headers", "Authorization, X-Webitel-Access, Cookie, Content-Type, "+
		"Connection, Upgrade, Sec-Websocket-Version, Sec-Websocket-Extensions, Sec-Websocket-Key, Sec-Websocket-Protocol, "+
		"X-XSRF-Token, "+ // Axios frontend
		"X-Requested-With",
	)
	h.Set("Access-Control-Allow-Origin", origin)
}

// delCORSHeaders removes the cross-origin permission headers
func delCORSHeaders(h http.Header) {
	h.Del("Access-Control-Allow-Credentials")
	h.Del("Access-Control-Allow-Methods")
	h.Del("Access-Control-Allow-Headers")
	h.Del("Access-Control-Allow-Origin")
}

// Preflight answers the CORS preflight request against the gateway's allow origin list
func (c *WebChatBot) Preflight(rsp http.ResponseWriter, req *http.Request) {
	header := rsp.Header()
	if !c.Websocket.CheckOrigin(req) {
		delCORSHeaders(header)
		rsp.WriteHeader(http.StatusForbidden)

		return
	}

	setCORSHeaders(header, req.Header.Get(hdrOrigin))
	rsp.WriteHeader(http.StatusOK)
}

// Receiver
// WebHook callback http.Handler
//
// // bot := BotProvider(agent *Gateway)
// ...
// recv := Update{/* decode from notice.Body */}
// err = c.Gateway.Read(notice.Context(), recv)
//
//	if err != nil {
//		http.Error(res, "Failed to deliver .Update notification", http.StatusBadGateway)
//		return // 502 Bad Gateway
//	}
//
// reply.WriteHeader(http.StatusOK)
func (c *WebChatBot) WebHook(rsp http.ResponseWriter, req *http.Request) {

	// CORS: Methods
	switch req.Method {
	case http.MethodPost:
		// Upload MultiMedia(!)
	case http.MethodGet:
		// WebsocketUpgrade(req)
	default:
		c.Websocket.Error(rsp, req, http.StatusMethodNotAllowed, nil)
		return // (405) Method Not Allowed
	}

	// CORS: Origin
	origin := req.Header.Get(hdrOrigin)
	responseHeader := rsp.Header()
	if !c.Websocket.CheckOrigin(req) {
		// Sanitize from HTTP Gateway Main Handler
		delCORSHeaders(responseHeader)
		c.Websocket.Error(rsp, req, http.StatusForbidden,
			fmt.Errorf("Origin: %s; Not Allowed", origin),
		)
		return
	}

	setCORSHeaders(responseHeader, origin)

	if strings.HasSuffix(req.URL.Path, bot.CaptchaSuffix) {
		if c.Captcha != nil && c.Captcha.Enabled() {

			switch req.Method {
			case http.MethodGet:
			// legal
			default:
				rsp.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			c.Captcha.HandleCaptcha(rsp, req)
			return
		} else {
			rsp.WriteHeader(http.StatusNotImplemented)
			return
		}
	}
	// POST /media?filename=
	if req.Method == http.MethodPost {
		c.uploadMultiMedia(rsp, req)
		return
	}

	// GET /websocket
	if !websocket.IsWebSocketUpgrade(req) {
		// TODO: handle other supported options here
		// http.ServeFile(rsp, req, "~/webitel/chat/bot/webchat/webchat.html")
		c.Websocket.Error(rsp, req, http.StatusBadRequest, nil)
		// // http.Error(rsp, "400 Bad Request", http.StatusBadRequest)
		return
	}

	// Authorization
	var room *webChat
	deviceID, ok := webChatDeviceID(req)
	if !ok || deviceID == "" {
		// // Definitely: creating NEW client !
		// if !httpIsSecure(req) {
		// 	c.Websocket.Error(rsp, req, http.StatusMethodNotAllowed,
		// 		fmt.Errorf("Chat: secure connection required"),
		// 	)
		// 	// http.Error(rsp,
		// 	// 	"chat: secure connection required",
		// 	// 	 http.StatusBadRequest,
		// 	// )
		// 	return
		// }
		// Generate NEW client (+device) ID !
		deviceID = generateRandomString(32)

	} else {

		c.RWMutex.RLock() // +R
		room = c.chat[deviceID]
		c.RWMutex.RUnlock() // -R

	}

	if room == nil {

		endUser := &bot.Account{
			ID:        0,
			FirstName: "Web",
			LastName:  "Chat",
			Username:  "",
			Channel:   c.String(),
			Contact:   deviceID,
		}
		// Find -or- Create chat User (client) !
		channel, err := c.Gateway.GetChannel(
			context.TODO(), deviceID, endUser,
		)

		if err != nil {
			// MAY: bot is disabled !
			c.Gateway.Log.Error("Failed to .GetChannel()",
				slog.Any("error", err),
			)
			// Failed locate chat channel !
			re := errs.FromError(err)
			if re.Code == 0 {
				re.Code = (int32)(http.StatusBadGateway)
			}
			// conn.Write(!)
			http.Error(rsp, re.Detail, (int)(re.Code))
			return // 503 Bad Gateway
		}

		room = &webChat{

			Bot:     c,
			Channel: channel,

			send: make(chan func(), 1), // buffered
			done: make(chan struct{}),

			msgi: make(map[int64]int, 32),
			msgs: make([]*chat.Message, 0, 32),
		}

		size := c.Websocket.WriteBufferSize
		if size > 0 { // reinit
			room.wbuf.Grow(size)
			room.wbuf.Reset()
		}
	}
	// Set-Cookie: cid=; IF not provided, or reissue as Partitioned over TLS
	if secure := httpIsSecure(req); !ok || secure {
		// Proxy-Path:
		cookiePath := "/"
		if siteURL, err := url.Parse(c.Gateway.Internal.URL); err == nil {
			cookiePath = siteURL.Path // Resolve path prefix from public URL
		}
		cookiePath = strings.TrimRight(cookiePath, "/") + req.URL.Path
		if ok {
			// Drop the unpartitioned cid, shared by all sites
			unpartitioned := &http.Cookie{
				Name:     "cid",
				Path:     cookiePath,
				MaxAge:   -1,
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteNoneMode,
			}
			responseHeader.Add(hdrSetCookie, unpartitioned.String())
		}
		// Set-Cookie:
		cookie := &http.Cookie{
			Name:  "cid",
			Value: deviceID,   // unique client + device identifier
			Path:  cookiePath, // req.URL.Path, // "/"+ c.Profile.UrlId, // TODO: prefix from NGINX proxy location
			// Domain:     domain, // req.Header.Get("Host"),
			Expires: cookieNeverExp, // 2147483648 (2^31)
			// RawExpires: "",
			MaxAge:   0,
			Secure:   secure, // req.URL.Schema == "https"
			HttpOnly: true,
			// Cross-origin ([site]: example.com <-> [chat]: webitel.com) Set-Cookie
			// NOTE: https://developer.mozilla.org/de/docs/Web/HTTP/Headers/Set-Cookie/SameSite#none
			SameSite: http.SameSiteNoneMode, // http.SameSiteLaxMode,
			// Separate cid per top-level site
			Partitioned: secure,
			// Raw:        "",
			// Unparsed:   nil,
		}
		if !cookie.Secure {
			cookie.SameSite = http.SameSiteLaxMode
		}
		responseHeader.Add(hdrSetCookie, cookie.String())
	}

	// UPGRADE: connection protocol !
	conn, err := c.Websocket.Upgrade(rsp, req, responseHeader)

	// NOTE: req released !
	if err != nil {
		c.Log.Error(err.Error(),
			slog.Any("error", err),
		)
		return
	}

	c.join(room, conn)
}

// // routine opened c.chat channel(s); read messages ...
// func (c *WebChatBot) runtime(ctx context.Context) {

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			break
// 		}
// 	}
// }

// ChatInfo state message
type webChatInfo struct {
	Id   string       `json:"id"`
	User *bot.Account `json:"user"`
	// Options
	SendTimeout  int32 `json:"send_timeout,omitempty"`   // seconds
	MediaMaxSize int64 `json:"media_max_size,omitempty"` // bytes
	// History
	Msgs []*chat.Message `json:"msgs,omitempty"`
}

func (c *WebChatBot) join(client *webChat, conn *websocket.Conn) {

	chatID := client.ChatID
	primary := len(client.conn) == 0
	// PUSH: chatInfo !
	posted := client.post(func() {
		// build
		chatInfo := webChatInfo{
			Id:   client.ChannelID,
			User: &client.Account,
			Msgs: client.msgs,
			// Options
			SendTimeout:  int32(c.WriteTimeout.Seconds()),
			MediaMaxSize: c.mediaMaxSizeLimit(),
		}
		jsonb, ok := client.encodeJSON(chatInfo) // json.Marshal(chatInfo)
		err := client.sendFrame(conn, websocket.TextMessage, jsonb)
		// if err != nil {
		// 	// client.conn = append(client.conn[0:i], client.conn[i+1:]...)
		// 	// _ = conn.Close()
		// }
		if ok && err == nil {
			// PUSH: to .writePump()
			client.conn = append(client.conn, conn)
		}
	})
	if !posted {
		// bot is stopping
		_ = conn.Close()
		return
	}
	// conn.SetCloseHandler(func(code int, text string) error {
	// 	for i := 0; i < len(client.conn); i++ {
	// 		if client.conn[i] == conn {
	// 			client.conn = append(client.conn[0:i], client.conn[i+1:]...)
	// 			client.Log.Warn().Str("ws", conn.RemoteAddr().String()).Msg("REMOVED")
	// 			break
	// 		}
	// 	}
	// 	return nil
	// })
	// JOIN (!)
	c.RWMutex.Lock() // +RW
	room, ok := c.chat[chatID]
	if ok && room == client {
		// // TODO: duplicate this chat connection
		// // go client.readPump(conn)
		c.RWMutex.Unlock() // -RW
		// DO NOT START WRITE ROUTINE !!!
		primary = false
	} else if room != nil {
		c.RWMutex.Unlock() // -RW
		panic("WebChatBot.join(): duplicate chat room id")
	} else {
		// Register NEW !
		c.chat[client.ChatID] = client
		c.RWMutex.Unlock() // -RW
		// secondary = false
		client.Log.Info("JOIN")
	}

	// STARTUP (!)
	if primary { // primary
		// TODO: show chatInfo
		if client.Channel.IsNew() {
			// /start
			commandStart := bot.Update{

				// ChatID: strconv.FormatInt(recvMessage.Chat.ID, 10),

				User:  &client.Account,
				Chat:  client.Channel,
				Title: client.Channel.Title,

				Message: &chat.Message{
					Type: "text",
					Text: "/start",
				},
			}

			err := client.Gateway.Read(context.TODO(), &commandStart)

			if err != nil {
				client.Log.Error("START",
					slog.Any("error", err),
				)
			} else {
				client.Log.Info("START")
			}

		} else {

			// RECOVER from DB !..
		}

		go client.writePump()

	} else { // secondary ...

	}

	go client.readPump(conn)
}

// WebChatRequest message envelope
type webChatRequest struct {
	Id      *json.RawMessage `json:"seq,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  interface{}      `json:"params,omitempty"`
	Message *chat.Message    `json:"message,omitempty"` // { method: "send" } as default
}

// WebChatResponse message envelope
type webChatResponse struct {
	Id      *json.RawMessage `json:"seq,omitempty"`
	Error   string           `json:"error,omitempty"`
	Result  interface{}      `json:"result,omitempty"`  // generic
	Message *chat.Message    `json:"message,omitempty"` // chat message update
}

// single websocket [conn]ection READer routine
func (c *webChat) readPump(conn *websocket.Conn) {
	defer func() {
		// // c.RWMutex.Lock() //   +RW
		select { // sync remove operation
		case c.send <- func() {
			// [sync] remove this conn
			var ok bool
			for i, this := range c.conn {
				if ok = (this == conn); ok {
					c.conn = append(c.conn[:i], c.conn[i+1:]...)
					break
				}
			}
			// if ok {
			// 	c.Log.Info().
			// 		Str("ws", conn.RemoteAddr().String()).
			// 		Msg("[WS] >>> READ.Close(!) <<< OK")
			// } else {
			// 	c.Log.Warn().
			// 		Str("ws", conn.RemoteAddr().String()).
			// 		Msg("[WS] >>> READ.Close(!) <<< NOT FOUND")
			// }
			// // NOTE: DO NOT c.closed = true due to
			// // page reloaded conn may return !
		}:
		case <-c.done:
			// writePump drops all connections itself
		default:
			c.Log.Error("[WS] >>> READ.Close(!) <<< OMITTED",
				slog.String("ws", conn.RemoteAddr().String()),
			)
			// FIXME: Expect to be closed !
			// How to check it's NOT but full ?
		}

		// c.RWMutex.Unlock() // -RW
		_ = conn.Close() // Undelaying TCP
		// if err := conn.Close(); err != nil {
		// 	c.Log.Err(err).
		// 		Str("ws", conn.RemoteAddr().String()).
		// 		Msg("[WS] >>> READ.Close(!) <<<")
		// } else {
		// 	c.Log.Warn().
		// 		Str("ws", conn.RemoteAddr().String()).
		// 		Msg("[WS] >>> READ.Close(!) <<<")
		// }

	}()

	pongTimeout := c.Bot.ReadTimeout

	conn.SetReadLimit(c.Bot.MessageMaxSize)
	conn.SetReadDeadline(time.Now().Add(pongTimeout))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(pongTimeout))
		return nil
	})
	c.Log.Info("[WS] >>> Listen <<<",
		slog.String("ws", conn.RemoteAddr().String()),
	)

	// reader := bytes.NewReader(nil)

	for {

		// typeOf, data, err := conn.ReadMessage()
		_, data, err := conn.ReadMessage()

		if err != nil {
			if websocket.IsUnexpectedCloseError(
				err, websocket.CloseGoingAway,
				websocket.CloseAbnormalClosure,
				websocket.CloseNoStatusReceived, // FIXME: Normal Close just with NO status text provided ?
			) {
				c.Log.Error("READ.Unexpected(!)",
					slog.Any("error", err),
					slog.String("ws", conn.RemoteAddr().String()),
				)
			} else {
				// 	c.Log.Warn().Err(err).
				// 		Str("ws", conn.RemoteAddr().String()).
				// 		Msg("READ.Expected(+)")
				// _ = conn.WriteMessage(
				// 	websocket.CloseMessage, // []byte{},
				// 	websocket.FormatCloseMessage(
				// 		websocket.CloseNormalClosure,
				// 		"BYE",
				// 	),
				// )
			}
			return // runtime
		}
		// validate request
		var (
			msg *chat.Message
			req webChatRequest
			res webChatResponse
		)

		err = json.Unmarshal(data, &req)

		// if err == nil && request.ID == nil || len(*request.ID) == 0 {
		// 	// SEND: {"error": "request.id required but missing"}
		// 	err = fmt.Errorf("request.id required but missing")
		// 	break // loop: readPump
		// }

		// Respond TO Request ...
		res.Id = req.Id

		switch strings.ToLower(req.Method) {
		case "send", "": // default: "send"
			if msg = req.Message; msg == nil {
				err = fmt.Errorf("send: message is missing")
			} else {
				err = c.sanitizeMessage(msg)
			}
		default:
			// SEND: {"error": "method not allowed"}
			err = fmt.Errorf("method=%q not allowed", req.Method)
		}

		// message = bytes.TrimSpace(bytes.Replace(message, newline, space, -1))
		// // c.hub.broadcast <- message
		if err == nil {
			err = c.Bot.Read(
				context.TODO(),
				&bot.Update{
					ID:    0,
					Chat:  c.Channel,
					User:  &c.Account,
					Title: "",
					// Event:   msg.GetType(), // "text"
					Message: msg,
				},
			)
		}

		// if err != nil {
		// 	// c.Log.Err(err).Msg("Failed to deliver message")
		// }
		if err != nil {
			res.Error = err.Error()
			c.Log.Error("Request Error",
				slog.Any("error", err),
				slog.String("ws", conn.RemoteAddr().String()),
			)
			// panic(err)
			// TODO: send reply to originator channel only !
		} else {
			res.Message = msg
		}
		// encoded result message
		respData, _ := c.encodeJSON(res)
		// respData, err := json.Marshal(res)
		// if err != nil {
		// 	res.Error = err.Error()
		// 	res.Message = nil
		// 	respData, _ = json.Marshal(res)
		// }

		// broadcast to sibling connection(s)
		broadcast := func() {

			if res.Error != "" {
				// Just respond with NO broadcast
				_ = c.sendFrame(conn, websocket.TextMessage, respData)
				return
			}
			// Push history ...
			c.pushMessage(msg)
			// Send response ...
			_ = c.sendFrame(conn, websocket.TextMessage, respData)

			// encoded notify message
			var noteData []byte
			for i := len(c.conn) - 1; i >= 0; i-- {
				peer := c.conn[i]
				if peer == conn {
					// c.sendFrame(conn, websocket.TextMessage, resultData)
					continue // self
				}
				if len(noteData) == 0 {
					update := webChatResponse{
						Message: msg,
					}
					// noteData, _ = json.Marshal(update)
					noteData, _ = c.encodeJSON(update)
				}
				_ = c.sendFrame(peer, websocket.TextMessage, noteData)
			}
		}

		select {
		case c.send <- broadcast:
		default:
			c.Log.Warn("Broadcast to closed(c.send) channel")
			return
		}
	}
}

// webChat room WRITEr routine (multiplexor)
func (c *webChat) writePump() {
	// Send PINGs to peer with this period.
	// Must be less than c.Bot.ReadTimeout.
	pingInterval := (c.Bot.ReadTimeout * 9) / 10
	pingTracker := time.NewTicker(pingInterval)
	// bot shutdown: chat stays open, client reconnects later
	stopped := false

	defer func() {
		pingTracker.Stop()
		// // c.Conn.Close()
		// for _, conn := range c.conn {
		// 	conn.Close()
		// }
		// if len(c.conn) == 0 {
		c.Bot.RWMutex.Lock() // +RW
		found := (c == c.Bot.chat[c.ChatID])
		if found {
			delete(c.Bot.chat, c.ChatID)
		}
		c.Bot.RWMutex.Unlock() // -RW
		// Ensure service closed this chat !
		if c.Channel.Closed == 0 && !stopped {
			_ = c.Channel.Close()
		}
		if found {
			c.Log.Warn("[WS] <<< STOP >>>")
		}
		// }
		// c.Log.Warn().Msg("[WS] >>> Shutdown <<<")
	}()

	c.Log.Info("[WS] >>> START <<<")

	for {
		select {
		case send := <-c.send:
			// sync
			send()

		case <-c.done:
			stopped = true
			for i := 0; i < len(c.conn); i++ {
				conn := c.conn[i]
				_ = conn.SetWriteDeadline(
					time.Now().Add(c.Bot.WriteTimeout),
				)
				err := conn.WriteMessage(
					websocket.CloseMessage, // []byte{},
					websocket.FormatCloseMessage(
						websocket.CloseNormalClosure,
						"BYE",
					),
				)
				if err != nil {
					c.Log.Error("WRITE.Close(!)",
						slog.Any("error", err),
						slog.String("ws", conn.RemoteAddr().String()),
					)
				} else {
					c.Log.Warn("WRITE.Close(!)",
						slog.String("ws", conn.RemoteAddr().String()),
					)
				}
				defer conn.Close()
			}
			c.conn = c.conn[:0]
			c.closed = true

		case <-pingTracker.C:

			for i := len(c.conn) - 1; i >= 0; i-- {
				conn := c.conn[i]
				_ = conn.SetWriteDeadline(time.Now().Add(c.Bot.WriteTimeout))
				err := conn.WriteMessage(websocket.PingMessage, nil)
				if err != nil {
					// [sync] remove: bad connection ...
					c.conn = append(c.conn[0:i], c.conn[i+1:]...)
					c.Log.Error("PING",
						slog.Any("error", err),
						slog.String("ws", conn.RemoteAddr().String()),
					)
				} else {
					c.Log.Debug("PING",
						slog.String("ws", conn.RemoteAddr().String()),
					)
				}
			}
			// Next PING: no connections !..
			// Force close this chat !
			if len(c.conn) == 0 {
				// _ = c.Channel.Close()
				// go c.Channel.Close()
				// continue // Gracefully shutdown this chat room !
				c.closed = true
				break // select
			}
		}

		if c.closed && len(c.conn) == 0 {
			break // for
		}
	}
}

// sendFrame writes given frame message data to single conn
func (c *webChat) sendFrame(conn *websocket.Conn, typeof int, data []byte) (err error) {

	defer func() {
		if err != nil {
			for i := 0; i < len(c.conn); i++ {
				if c.conn[i] == conn {
					c.conn = append(c.conn[0:i], c.conn[i+1:]...)
					break
				}
			}
			conn.Close() // FIXME: will catch on .readPump(?)
		}
	}()

	err = conn.SetWriteDeadline(time.Now().Add(c.Bot.WriteTimeout))

	if err != nil {
		c.Log.Error("WS.SetWriteDeadline(!)",
			slog.Any("error", err),
			slog.String("ws", conn.RemoteAddr().String()),
		)
		return // err
	}
	// if !ok {
	// 	// The hub closed the channel.
	// 	conn.WriteMessage(websocket.CloseMessage, []byte{})
	// 	return
	// }

	var w io.WriteCloser
	w, err = conn.NextWriter(typeof)
	if err != nil {
		// if err == websocket.ErrCloseSent {}
		c.Log.Error("WS.NextWriter(!)",
			slog.Any("error", err),
			slog.String("ws", conn.RemoteAddr().String()),
		)
		return // err
	}

	_, err = w.Write(data)
	if err != nil {
		c.Log.Error("WS.Write(!)",
			slog.Any("error", err),
			slog.String("ws", conn.RemoteAddr().String()),
		)
		return // err
	}

	// // Add queued chat messages to the current websocket message.
	// n := len(c.send)
	// for i := 0; i < n; i++ {
	// 	w.Write(newline)
	// 	w.Write(<-c.send)
	// }

	err = w.Close()
	if err != nil {
		c.Log.Error("WS.Flush(!)",
			slog.Any("error", err),
			slog.String("ws", conn.RemoteAddr().String()),
		)
		return // err
	}

	c.Log.Debug("WS.Write(!)",
		slog.String("data", string(data)),
		slog.String("ws", conn.RemoteAddr().String()),
	)

	return // nil
}

// encodes given message m to JSON
// using prepared buffer for writing
// [MUST]: Be SYNC; Protect call with c.Bot.send <- func() { /*ONLY!*/ }
func (c *webChat) encodeJSON(m interface{}) (data []byte, ok bool) {

	buf := &c.wbuf
	buf.Reset()

	enc := json.NewEncoder(buf)
	err := enc.Encode(m)

	// Marshal: +OK
	if err == nil {
		return buf.Bytes(), true
	}

	// Marshal: -ERR
	res := webChatResponse{}

	switch obj := m.(type) {
	case webChatResponse:
		res.Id = obj.Id
	case *webChatResponse:
		res.Id = obj.Id
	}

	res.Error = err.Error()

	buf.Reset()
	_ = enc.Encode(res)

	return buf.Bytes(), false
}

// broadcast given message m to all peer connections
// [MUST]: Be SYNC; Protect call with c.Bot.send <- func() { /*ONLY!*/ }
func (c *webChat) broadcast(m interface{}) {
	// err := chat.Conn.WriteJSON(update)

	// Encode JSON once for all recepients ...
	// jsonb, _ := json.Marshal(e)
	jsonb, _ := c.encodeJSON(m)

	for i := len(c.conn) - 1; i >= 0; i-- {
		_ = c.sendFrame(c.conn[i], websocket.TextMessage, jsonb)
		// if err != nil {
		// 	// NOTE: removes c.conn[i], but we are moving backwards !
		// }
	}
}

func init() {
	// Register "webchat" provider ...
	bot.Register(provider, New)
}
