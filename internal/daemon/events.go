package daemon

import (
	"encoding/json"
	"sync"
)

const eventBuffer = 512

type usageRecorded struct {
	Type         string `json:"type"`
	At           string `json:"at"`
	App          string `json:"app"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CostMicros   int64  `json:"costMicros"`
	Status       string `json:"status"`
	HTTPStatus   int    `json:"httpStatus"`
	RequestID    string `json:"requestId"`
	Known        bool   `json:"known"`
	RunID        string `json:"runId"`
}

type requestRejected struct {
	Type      string `json:"type"`
	At        string `json:"at"`
	App       string `json:"app"`
	Provider  string `json:"provider"`
	Reason    string `json:"reason"`
	RequestID string `json:"requestId"`
}

type appChanged struct {
	Type   string `json:"type"`
	At     string `json:"at"`
	App    string `json:"app"`
	Action string `json:"action,omitempty"`
}

type keyChanged struct {
	Type     string `json:"type"`
	At       string `json:"at"`
	Provider string `json:"provider"`
	Action   string `json:"action"`
}

type approvalRequested struct {
	Type           string `json:"type"`
	At             string `json:"at"`
	ID             string `json:"id"`
	App            string `json:"app"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	EstimateMicros int64  `json:"estimateMicros"`
	ExpiresAt      string `json:"expiresAt"`
	Known          bool   `json:"known"`
	RunID          string `json:"runId"`
}

type approvalResolved struct {
	Type     string `json:"type"`
	At       string `json:"at"`
	ID       string `json:"id"`
	App      string `json:"app"`
	Decision string `json:"decision"`
}

type message struct {
	kind string
	data []byte
}

type subscriber struct {
	messages chan message
	once     sync.Once
}

func (s *subscriber) close() { s.once.Do(func() { close(s.messages) }) }

type EventHub struct {
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
}

func NewEventHub() *EventHub { return &EventHub{subs: map[*subscriber]struct{}{}} }

func (h *EventHub) Publish(event any) {
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &head) != nil || head.Type == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		select {
		case sub.messages <- message{kind: head.Type, data: data}:
		default:
			delete(h.subs, sub)
			sub.close()
		}
	}
}

func (h *EventHub) subscribe() *subscriber {
	sub := &subscriber{messages: make(chan message, eventBuffer)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		sub.close()
		return sub
	}
	h.subs[sub] = struct{}{}
	return sub
}

func (h *EventHub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[sub]; ok {
		delete(h.subs, sub)
		sub.close()
	}
}

func (h *EventHub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for sub := range h.subs {
		delete(h.subs, sub)
		sub.close()
	}
}
