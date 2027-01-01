package daemon

import (
	"context"
	"sync"
	"time"
)

const (
	allowed    = "allowed"
	denied     = "denied"
	expired    = "expired"
	clientGone = "client"
)

type ApprovalQueue struct {
	mu      sync.Mutex
	waiting map[string]chan string
	closed  bool
}

func NewApprovalQueue() *ApprovalQueue {
	return &ApprovalQueue{waiting: map[string]chan string{}}
}

func (q *ApprovalQueue) open(id string) <-chan string {
	answer := make(chan string, 1)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		answer <- denied
		return answer
	}
	q.waiting[id] = answer
	return answer
}

func (q *ApprovalQueue) wait(ctx context.Context, id string, answer <-chan string, timeout time.Duration) string {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case decision := <-answer:
		if ctx.Err() != nil {
			return clientGone
		}
		return decision
	case <-timer.C:
		if q.drop(id) {
			return expired
		}
		return <-answer
	case <-ctx.Done():
		q.drop(id)
		return clientGone
	}
}

func (q *ApprovalQueue) drop(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, found := q.waiting[id]
	delete(q.waiting, id)
	return found
}

func (q *ApprovalQueue) Decide(id, decision string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	answer, found := q.waiting[id]
	if !found {
		return false
	}
	delete(q.waiting, id)
	answer <- decision
	return true
}

func (q *ApprovalQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	for id, answer := range q.waiting {
		delete(q.waiting, id)
		answer <- denied
	}
}
