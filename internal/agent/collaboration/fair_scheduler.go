package collaboration

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Scheduling order is a process-local hint. Only a successful durable claim
// advances the rotation; no queue entry grants access to any group.
type fairKey struct {
	tenant uint64
	user   string
	group  string
}

type fairScheduler struct {
	mu        sync.Mutex
	sequence  uint64
	tickets   map[fairKey]uint64
	localWait map[fairKey]time.Time
	lastLocal map[fairKey]time.Time
	retries   []*workerSlot
}

func (k fairKey) tenantKey() fairKey { return fairKey{tenant: k.tenant} }
func (k fairKey) userKey() fairKey   { return fairKey{tenant: k.tenant, user: k.user} }

type fairScope struct {
	scope  Scope
	key    fairKey
	passes int
}

type (
	fairUser   struct{ groups []fairScope }
	fairTenant struct{ users []*fairUser }
	fairRound  struct{ tenants []*fairTenant }
)

// Build three nested queues in last-admission order. New arrivals queue
// behind existing waiters, even if updated_at changes on every heartbeat.
func (r *Runtime) fairOrder(scopes []Scope, localOnly bool) *fairRound {
	items := make([]fairScope, 0, len(scopes))
	for _, s := range scopes {
		actor := s.UserID
		if r.SchedulingUser != nil {
			if key := r.SchedulingUser(s); key != "" {
				actor = key
			}
		}
		items = append(items, fairScope{scope: s, key: fairKey{tenant: s.TenantID, user: actor, group: s.ID}})
	}
	f := &r.fair
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tickets == nil {
		f.tickets = make(map[fairKey]uint64)
	}
	active := make(map[fairKey]uint64, len(items))
	if localOnly {
		now := time.Now()
		if f.lastLocal == nil {
			f.lastLocal = make(map[fairKey]time.Time)
		}
		for key, until := range f.lastLocal {
			if !now.Before(until) {
				delete(f.lastLocal, key)
				delete(f.tickets, key)
				delete(f.localWait, key)
			}
		}
		for _, item := range items {
			until := now.Add(max(4*r.Poll, time.Second))
			f.lastLocal[item.key] = until
			f.lastLocal[item.key.userKey()] = until
			f.lastLocal[item.key.tenantKey()] = until
		}
	}
	for _, item := range items {
		for _, k := range []fairKey{item.key.tenantKey(), item.key.userKey(), item.key} {
			if f.tickets[k] == 0 {
				f.sequence++
				f.tickets[k] = f.sequence
			}
			active[k] = f.tickets[k]
		}
	}
	if !localOnly {
		f.tickets = active
	}
	slices.SortFunc(items, func(a, b fairScope) int { return f.compare(a.key, b.key) })
	q := &fairRound{}
	var prev fairKey
	var t *fairTenant
	var u *fairUser
	for _, item := range items {
		if t == nil || prev.tenant != item.key.tenant {
			t = &fairTenant{}
			q.tenants = append(q.tenants, t)
			u = nil
		}
		if u == nil || prev.user != item.key.user {
			u = &fairUser{}
			t.users = append(t.users, u)
		}
		u.groups = append(u.groups, item)
		prev = item.key
	}
	return q
}

func (f *fairScheduler) compare(a, b fairKey) int {
	if a.tenant != b.tenant {
		return cmp.Compare(f.tickets[a.tenantKey()], f.tickets[b.tenantKey()])
	}
	if a.user != b.user {
		return cmp.Compare(f.tickets[a.userKey()], f.tickets[b.userKey()])
	}
	return cmp.Compare(f.tickets[a], f.tickets[b])
}

func (q *fairRound) pop() (fairScope, bool) {
	t := q.tenants[0]
	u := t.users[0]
	item := u.groups[0]
	return item, len(q.tenants) == 1 && len(t.users) == 1 && len(u.groups) == 1
}

func (q *fairRound) advance(requeue bool) {
	t := q.tenants[0]
	u := t.users[0]
	item := u.groups[0]
	u.groups = u.groups[1:]
	t.users = t.users[1:]
	q.tenants = q.tenants[1:]
	if requeue {
		item.passes++
		u.groups = append(u.groups, item)
	}
	if len(u.groups) > 0 {
		t.users = append(t.users, u)
	}
	if len(t.users) > 0 {
		q.tenants = append(q.tenants, t)
	}
}

// Reserve before the CAS so concurrently ticking a channel cannot overbook
// the last slot. Zero capacity still runs cancellation, lease expiry and lookup.
func (r *Runtime) reserveSlots(key fairKey, single, localOnly bool) int {
	f := &r.fair
	f.mu.Lock()
	defer f.mu.Unlock()
	ahead := 0
	if localOnly && r.MaxRunning > 0 {
		now := time.Now()
		for other, until := range f.localWait {
			if !now.Before(until) {
				delete(f.localWait, other)
				continue
			}
			if f.compare(other, key) < 0 {
				ahead++
			}
		}
	}
	slots := 1
	if single {
		slots = max(1, min(r.Concurrency, types.MaxCollaborationConcurrency))
	}
	if r.MaxRunning > 0 {
		slots = min(slots, max(0, r.MaxRunning-int(r.running.Load())-ahead))
	}
	r.running.Add(int64(slots))
	return slots
}

func (r *Runtime) settleSlots(key fairKey, slots, claimed int, waiting, localOnly bool) {
	f := &r.fair
	f.mu.Lock()
	defer f.mu.Unlock()
	r.running.Add(int64(claimed - slots))
	r.resumeReadyLocked()
	if claimed > 0 {
		f.sequence++
		f.tickets[key.tenantKey()], f.tickets[key.userKey()], f.tickets[key] = f.sequence, f.sequence, f.sequence
	}
	// A turn-local tick cannot run another channel's work. Remember a
	// temporarily blocked peer, but never stall on an abandoned caller.
	if localOnly {
		if waiting {
			if f.localWait == nil {
				f.localWait = make(map[fairKey]time.Time)
			}
			f.localWait[key] = time.Now().Add(max(4*r.Poll, time.Second))
		} else {
			delete(f.localWait, key)
		}
	}
}
