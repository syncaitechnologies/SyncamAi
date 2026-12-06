package alerting

import (
	"context"
	"sync"
	"testing"
	"time"
)

type slowNotifier struct {
	mu    *sync.Mutex
	order *[]string
	name  string
	delay time.Duration
}

func (n slowNotifier) AlertCreated(context.Context, Alert, []string) {
	time.Sleep(n.delay)
	n.mu.Lock()
	*n.order = append(*n.order, n.name)
	n.mu.Unlock()
}

func TestNotifiersRunEveryChannelConcurrently(t *testing.T) {
	var mu sync.Mutex
	order := []string{}
	notifiers := Notifiers{
		slowNotifier{mu: &mu, order: &order, name: "slow", delay: 50 * time.Millisecond},
		nil,
		slowNotifier{mu: &mu, order: &order, name: "fast"},
	}
	notifiers.AlertCreated(context.Background(), Alert{}, nil)
	if len(order) != 2 || order[0] != "fast" || order[1] != "slow" {
		t.Fatalf("a slow channel must not delay the others, and all must finish: %v", order)
	}
}
