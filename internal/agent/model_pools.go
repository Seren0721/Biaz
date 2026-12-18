package agent

import (
	"baiz/internal/agent/scheduler"
	"sync"
)

type sharedModelPool struct {
	pool *scheduler.Pool
	refs int
}

var modelPoolMu sync.Mutex
var modelPools = map[string]*sharedModelPool{}

// Separate role runs in the same task share its model budget; the registry is removed when the final owner leaves.
// Interactive side-questions use an independent single-slot lane so user Q&A
// never starves behind saturated main/subagent tool loops.
func borrowModelPool(s Spec) (*scheduler.Pool, func()) {
	if s.TaskID == "" {
		return scheduler.New(s.Concurrency), func() {}
	}
	if s.RoleID == "side-question" {
		return scheduler.New(1), func() {}
	}
	key := s.Database + "/" + s.TaskID
	modelPoolMu.Lock()
	entry := modelPools[key]
	if entry == nil {
		entry = &sharedModelPool{pool: scheduler.New(s.Concurrency)}
		modelPools[key] = entry
	}
	entry.refs++
	modelPoolMu.Unlock()
	return entry.pool, func() {
		modelPoolMu.Lock()
		defer modelPoolMu.Unlock()
		entry.refs--
		if entry.refs == 0 {
			delete(modelPools, key)
		}
	}
}
