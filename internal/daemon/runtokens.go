package daemon

import (
	"sync"

	"github.com/ghostbytestudios/spndr/internal/core"
)

type runGrant struct {
	appID string
	runID string
}

type RunTokens struct {
	mu     sync.Mutex
	grants map[string]runGrant
}

func NewRunTokens() *RunTokens { return &RunTokens{grants: map[string]runGrant{}} }

func (t *RunTokens) Issue(appID, runID string) string {
	token := core.GenerateToken(core.RunTokenPrefix)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.grants[token.Hash] = runGrant{appID: appID, runID: runID}
	return token.Token
}

func (t *RunTokens) Revoke(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.grants, core.HashToken(token))
}

func (t *RunTokens) lookup(token string) (runGrant, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	grant, ok := t.grants[core.HashToken(token)]
	return grant, ok
}
