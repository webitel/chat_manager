package flow

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/micro/micro/v3/service/client"
	"github.com/micro/micro/v3/service/errors"
	"github.com/micro/micro/v3/service/registry"
	"github.com/micro/micro/v3/service/registry/memory"

	chat "github.com/webitel/chat_manager/api/proto/chat"
	bot "github.com/webitel/chat_manager/api/proto/workflow"
	"github.com/webitel/chat_manager/app"
	store "github.com/webitel/chat_manager/internal/repo/sqlx"
)

// fakeCache keeps the recvMessage token and the flow node of the conversation.
type fakeCache struct {
	store.CacheRepository

	token string
	node  string
}

func (c *fakeCache) ReadConfirmation(string) (string, error) { return c.token, nil }

func (*fakeCache) DeleteConfirmation(string) error { return nil }

func (c *fakeCache) ReadConversationNode(string) (string, error) { return c.node, nil }

func (c *fakeCache) DeleteConversationNode(string) error {
	c.node = ""

	return nil
}

// fakeFlow answers a delivery through the selector with deliverErr,
// and one straight to the node with probeErr until the schema is started again.
type fakeFlow struct {
	bot.FlowChatServerService

	deliverErr error
	probeErr   error
	startErr   error
	// overlap is how long a check waits for a concurrent one
	overlap time.Duration

	mx       sync.Mutex
	inflight int
	probes   []string // addresses asked
	tokens   []string // tokens delivered straight to the node
	started  []int32  // schemas started
}

func (f *fakeFlow) ConfirmationMessage(_ context.Context, req *bot.ConfirmationMessageRequest, opts ...client.CallOption) (*bot.ConfirmationMessageResponse, error) {
	var callOpts client.CallOptions
	for _, opt := range opts {
		opt(&callOpts)
	}

	if len(callOpts.Address) == 0 {
		return nil, f.deliverErr
	}

	f.mx.Lock()
	f.probes = append(f.probes, callOpts.Address...)
	f.tokens = append(f.tokens, req.GetConfirmationId())
	running := len(f.started) != 0
	f.inflight++
	f.mx.Unlock()

	for deadline := time.Now().Add(f.overlap); time.Now().Before(deadline) && f.inflightNow() < 2; {
		time.Sleep(time.Millisecond)
	}

	f.mx.Lock()
	f.inflight--
	f.mx.Unlock()

	if running {
		return &bot.ConfirmationMessageResponse{}, nil
	}

	return nil, f.probeErr
}

func (f *fakeFlow) inflightNow() int {
	f.mx.Lock()
	defer f.mx.Unlock()

	return f.inflight
}

func (f *fakeFlow) Start(_ context.Context, req *bot.StartRequest, _ ...client.CallOption) (*bot.StartResponse, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if f.startErr != nil {
		return nil, f.startErr
	}

	f.started = append(f.started, req.GetSchemaId())

	return &bot.StartResponse{}, nil
}

func (f *fakeFlow) delivered() []string {
	f.mx.Lock()
	defer f.mx.Unlock()

	return append([]string(nil), f.tokens...)
}

func (f *fakeFlow) calls() (probes []string, started []int32) {
	f.mx.Lock()
	defer f.mx.Unlock()

	return append([]string(nil), f.probes...), append([]int32(nil), f.started...)
}

const flowNode = "10.0.0.1:10030"

var (
	errLost    = errors.New(errnoSessionNotFound, "Conversation conv-1 not found", 404)
	errRefused = errors.InternalServerError("go.micro.client",
		`connection error: desc = "transport: Error while dialing: dial tcp 10.0.0.1:10030: connect: connection refused"`)
	errNoAnswer = errors.Timeout("go.micro.client", "context deadline exceeded")
)

// useRegistry replaces the registry for the test with one that has flow nodes at addrs.
func useRegistry(t *testing.T, addrs ...string) {
	t.Helper()

	reg := memory.NewRegistry()

	if len(addrs) != 0 {
		service := &registry.Service{Name: "workflow"}
		for _, addr := range addrs {
			service.Nodes = append(service.Nodes, &registry.Node{Id: "workflow-" + addr, Address: addr})
		}

		if err := reg.Register(service); err != nil {
			t.Fatalf("register: %v", err)
		}
	}

	prev := registry.DefaultRegistry
	registry.DefaultRegistry = reg

	t.Cleanup(func() { registry.DefaultRegistry = prev })
}

func TestChannelSendLost(t *testing.T) {
	tests := []struct {
		name       string
		restart    bool
		token      string
		node       string
		deliverErr error
		probeErr   error
		registered bool
		wantProbes int
		wantStart  int
	}{
		{name: "flow lost the conversation", restart: true, node: flowNode, probeErr: errLost, wantProbes: 1, wantStart: 1},
		{name: "flow node is gone", restart: true, node: flowNode, probeErr: errRefused, wantProbes: 1, wantStart: 1},
		{name: "flow runs the conversation", restart: true, node: flowNode, wantProbes: 1},
		{
			name: "older flow runs the conversation", restart: true, node: flowNode,
			probeErr: errors.New(errConfirmationNotFound, "Not found", 404), wantProbes: 1,
		},
		{
			name: "flow node does not answer", restart: true, node: flowNode,
			probeErr: errNoAnswer, registered: true, wantProbes: 1,
		},
		{
			name: "flow node does not answer and is gone from the registry", restart: true, node: flowNode,
			probeErr: errNoAnswer, wantProbes: 1, wantStart: 1,
		},
		{name: "flow node unknown", restart: true, probeErr: errLost},
		{name: "agent message or agent in the conversation", node: flowNode, probeErr: errLost},
		{
			name: "another node answered, the node of the conversation waits", restart: true, token: "tok", node: flowNode,
			deliverErr: errLost, wantProbes: 1,
		},
		{
			name: "the node of the conversation lost it while it waited", restart: true, token: "tok", node: flowNode,
			deliverErr: errLost, probeErr: errLost, wantProbes: 1, wantStart: 1,
		},
		{
			name: "agent message, the node lost the conversation", token: "tok", node: flowNode,
			deliverErr: errLost, probeErr: errLost, wantProbes: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.registered {
				useRegistry(t, flowNode)
			} else {
				useRegistry(t)
			}

			agent := &fakeFlow{deliverErr: tt.deliverErr, probeErr: tt.probeErr}
			c := NewChannel(slog.New(slog.DiscardHandler), &fakeCache{token: tt.token, node: tt.node}, agent)
			c.Chat.ConversationID = "conv-1"

			if err := c.Send(&chat.Message{Id: 1, Type: "text", Text: "hi"}, tt.restart); err != nil {
				t.Fatalf("Send() error = %v", err)
			}

			probes, started := agent.calls()
			if len(probes) != tt.wantProbes {
				t.Errorf("flow asked %v, want %d times", probes, tt.wantProbes)
			}

			for _, addr := range probes {
				if addr != flowNode {
					t.Errorf("flow asked at %s, want %s", addr, flowNode)
				}
			}

			if tokens := agent.delivered(); len(probes) != 0 && tokens[0] != tt.token {
				t.Errorf("token = %q, want %q", tokens[0], tt.token)
			}

			if len(started) != tt.wantStart {
				t.Errorf("flow started %d times, want %d", len(started), tt.wantStart)
			}
		})
	}
}

// A message written while flow is down keeps the node, the next one starts the schema once flow is back.
func TestChannelRestartAfterFlowDown(t *testing.T) {
	agent := &fakeFlow{
		probeErr: errRefused,
		startErr: errors.InternalServerError("go.micro.client", "service workflow: not found"),
	}
	c := NewChannel(slog.New(slog.DiscardHandler), &fakeCache{node: flowNode}, agent)
	c.Chat.ConversationID = "conv-1"

	if err := c.Send(&chat.Message{Id: 1, Type: "text", Text: "hi"}, true); err == nil {
		t.Fatal("Send() while flow is down: want error")
	}

	agent.probeErr, agent.startErr = errLost, nil

	if err := c.Send(&chat.Message{Id: 2, Type: "text", Text: "again"}, true); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	probes, started := agent.calls()
	if len(probes) != 2 || probes[1] != flowNode {
		t.Errorf("flow asked %v, want twice at %s", probes, flowNode)
	}

	if len(started) != 1 {
		t.Errorf("flow started %d times, want 1", len(started))
	}
}

// Messages written at once start the lost schema once, with the schema the conversation ran.
func TestSendMessageV1RestartsOnce(t *testing.T) {
	agent := &fakeFlow{probeErr: errLost, overlap: 50 * time.Millisecond}
	flowClient := NewClient(slog.New(slog.DiscardHandler), &fakeCache{node: flowNode}, agent)
	target := &app.Channel{
		Chat:      &app.Chat{ID: "conv-1", Channel: app.ChannelBot, Contact: "10"},
		DomainID:  1,
		Variables: map[string]string{"flow": "101"},
	}

	// the first message recovers the channel state, an agent writes it
	if err := flowClient.SendMessageV1(target, &chat.Message{Type: "text", Text: "hello"}, false); err != nil {
		t.Fatalf("SendMessageV1() error = %v", err)
	}

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := flowClient.SendMessageV1(target, &chat.Message{Type: "text", Text: "hi"}, true); err != nil {
				t.Errorf("SendMessageV1() error = %v", err)
			}
		})
	}

	wg.Wait()

	if _, started := agent.calls(); len(started) != 1 || started[0] != 101 {
		t.Fatalf("flow started %v, want [101]", started)
	}
}

// downRegistry is a registry that does not answer.
type downRegistry struct {
	registry.Registry
}

func (downRegistry) GetService(string, ...registry.GetOption) ([]*registry.Service, error) {
	return nil, errors.InternalServerError("consul", "connection refused")
}

func TestFlowNodeRegistered(t *testing.T) {
	tests := []struct {
		name  string
		nodes []string
		down  bool
		want  bool
	}{
		{name: "node registered", nodes: []string{"10.0.0.2:10030", flowNode}, want: true},
		{name: "another node registered", nodes: []string{"10.0.0.2:10030"}},
		{name: "no flow nodes"},
		{name: "registry does not answer", down: true, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useRegistry(t, tt.nodes...)

			if tt.down {
				registry.DefaultRegistry = downRegistry{}
			}

			if got, _ := flowNodeRegistered(flowNode); got != tt.want {
				t.Fatalf("flowNodeRegistered() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCallWrapKeepsHost(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantHost string
	}{
		{name: "node has no such token", err: errors.New(errConfirmationNotFound, "Not found", 404), wantHost: flowNode},
		{name: "node lost", err: errRefused, wantHost: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewChannel(slog.New(slog.DiscardHandler), &fakeCache{}, &fakeFlow{})
			c.Host = flowNode

			call := c.callWrap(func(context.Context, string, client.Request, any, client.CallOptions) error {
				return tt.err
			})

			if err := call(t.Context(), flowNode, nil, nil, client.CallOptions{}); err == nil {
				t.Fatal("call: want error")
			}

			if c.Host != tt.wantHost {
				t.Fatalf("host = %q, want %q", c.Host, tt.wantHost)
			}
		})
	}
}
