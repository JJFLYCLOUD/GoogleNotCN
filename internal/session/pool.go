package session

import "sync"

// ClientPool keeps a bounded number of long-lived per-device browser clients
// alive across rounds within one service process. Evicted clients are closed;
// their cookies have already been persisted to disk after every action.
type ClientPool struct {
	mu      sync.Mutex
	max     int
	seq     uint64
	entries map[string]*poolEntry
}

type poolEntry struct {
	client   Client
	lastUsed uint64
}

func NewClientPool(maxEntries int) *ClientPool {
	if maxEntries <= 0 {
		maxEntries = 24
	}
	return &ClientPool{max: maxEntries, entries: make(map[string]*poolEntry)}
}

// get returns an existing client or creates one. created reports whether the
// caller owns a freshly created cookie jar (and should load cookies from disk).
func (p *ClientPool) get(key string, create func() (Client, error)) (client Client, created bool, err error) {
	p.mu.Lock()
	if e, ok := p.entries[key]; ok {
		p.seq++
		e.lastUsed = p.seq
		c := e.client
		p.mu.Unlock()
		return c, false, nil
	}
	p.mu.Unlock()

	c, err := create()
	if err != nil {
		return nil, false, err
	}

	p.mu.Lock()
	if e, ok := p.entries[key]; ok {
		p.seq++
		e.lastUsed = p.seq
		existing := e.client
		p.mu.Unlock()
		c.Close()
		return existing, false, nil
	}
	var evicted Client
	if len(p.entries) >= p.max {
		var oldestKey string
		var oldest uint64
		for k, e := range p.entries {
			if oldestKey == "" || e.lastUsed < oldest {
				oldestKey, oldest = k, e.lastUsed
			}
		}
		if old, ok := p.entries[oldestKey]; ok {
			evicted = old.client
			delete(p.entries, oldestKey)
		}
	}
	p.seq++
	p.entries[key] = &poolEntry{client: c, lastUsed: p.seq}
	p.mu.Unlock()
	if evicted != nil {
		evicted.Close()
	}
	return c, true, nil
}

func (p *ClientPool) CloseAll() {
	p.mu.Lock()
	clients := make([]Client, 0, len(p.entries))
	for _, e := range p.entries {
		clients = append(clients, e.client)
	}
	p.entries = make(map[string]*poolEntry)
	p.mu.Unlock()
	for _, c := range clients {
		c.Close()
	}
}
