package octointegration

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/sync/errgroup"
)

// RelayBatchInput is reconstructed by the authorized channel from one immutable
// receipt. Never accept a model-generated roster or expose this as a send API.
// Each entry is an explicitly selected product and its own minimal question.
type RelayBatchInput struct {
	Parent   collaboration.Scope
	Products []RelayProductQuestion
}

// RelayProductQuestion limits one external lookup to the selected product.
type RelayProductQuestion struct {
	Product, Question string
	pin               relaySelectionPin
	lead              leadRelayAssignment
}

// RoutePart repeats current authorization for the approved destination.
// A later check cannot silently choose another product with the same name.
func (s *RelayStore) RoutePart(ctx context.Context, tenant uint64, in RelayRouteInput, q RelayProductQuestion) (RelayDecision, error) {
	in.Product, in.Question = q.Product, q.Question
	if q.lead.target.ID != "" {
		if q.lead.question != q.Question || q.pin.id != q.lead.target.ID || q.pin.revision != q.lead.target.Revision {
			return RelayDecision{}, ErrRelayDenied
		}
		in.lead = [3]leadRelayAssignment{q.lead}
	} else if in.lead[0].target.ID != "" {
		return RelayDecision{}, ErrRelayDenied
	}
	if q.pin.id != "" {
		in.pin = q.pin
		in.Planner = NewRelayPlanner(nil)
	}
	d, err := s.Route(ctx, tenant, in)
	if q.pin.id != "" && (d.TargetID != q.pin.id || d.Revision != q.pin.revision) {
		return RelayDecision{}, ErrRelayDenied
	}
	return d, err
}

// MultiRelayAdapter supplies read-only local retrieval (including authorized
// citation labels), validates audience access to the combined response, and
// binds the native receipt to exactly one trusted collaboration parent.
type MultiRelayAdapter interface {
	SingleRelayAdapter
	LoadRelayBatch(context.Context, uint64, RelayOrigin, string) (RelayBatchInput, error)
	ReadRelayLocal(context.Context, uint64, RelayOrigin, string) (string, error)
	CheckRelaySummary(context.Context, uint64, RelayOrigin, string, string) error
}

type relayJob struct {
	target                RelayTarget
	turn                  RelayTurn
	child, question, name string
}

var (
	relayCompareIntent  = regexp.MustCompile(`(?i)对比|比较|差异|异同|不同|区别|不一致|冲突|共同点|对照|\b(?:compare|comparison|differences?|vs)\b`)
	relaySkipComparison = regexp.MustCompile(`(?i)(?:不用|无需|不必|不要|别|不需要) *(?:进行)?(?:对比|比较|对照)|\b(?:do not|don't|no need to) compare\b`)
)

func relayWantsComparison(question string) bool {
	return relayCompareIntent.MatchString(question) && !relaySkipComparison.MatchString(question)
}

// RelayBatch is a parent-local capability. The scheduler persists only opaque
// request keys and generic outcomes, never source material or destinations.
type RelayBatch struct {
	store    *RelayStore
	adapter  MultiRelayAdapter
	binding  *collaboration.Binding
	channel  *types.ChannelCollaboration
	origin   RelayOrigin
	original string
	input    RelayBatchInput
	agent    string
	compare  bool
	jobs     []relayJob
	mu       sync.Mutex
	local    string
	hard     time.Time
	wait     time.Duration
}

func (b *RelayBatch) verify(ctx context.Context) error {
	p := b.binding
	if ctx.Err() != nil || p.Scope != b.input.Parent || p.Runtime.CheckParent(ctx, p.Scope, p.ParentOwner) != nil || b.channel.Reauthorize(ctx) != nil {
		return ErrRelayDenied
	}
	tenant := p.Scope.TenantID
	source, err := b.adapter.LoadRelayInput(ctx, tenant, b.origin, b.original)
	if errors.Is(err, ErrRelayNotSent) {
		return err
	}
	if err != nil || source.Origin != b.origin || source.AgentID != b.agent || source.LocalOnly || relayLocalOnly(source.Question) ||
		relayWantsComparison(source.Question) != b.compare {
		return ErrRelayDenied
	}
	live, err := b.adapter.LoadRelayBatch(ctx, tenant, b.origin, b.original)
	if errors.Is(err, ErrRelayNotSent) {
		return err
	}
	if err != nil || live.Parent != p.Scope || !slices.Equal(live.Products, b.input.Products) {
		return ErrRelayDenied
	}
	return nil
}

func (b *RelayBatch) resolve(ctx context.Context, q RelayProductQuestion) (relayJob, error) {
	var job relayJob
	text, err := relayPlainText(q.Question)
	if err != nil || q.Product == "" || relayLocalOnly(q.Question) {
		return job, ErrRelayDenied
	}
	tenant := b.input.Parent.TenantID
	if q.lead.target.ID == "" {
		q.Question = text
	}
	d, err := b.store.RoutePart(ctx, tenant, RelayRouteInput{Origin: b.origin, AgentID: b.agent}, q)
	if err != nil || !d.allowsProductPart() {
		return job, ErrRelayDenied
	}
	t, err := b.store.Target(ctx, tenant, d.TargetID)
	if err != nil || !t.Enabled || t.Revision != d.Revision || b.adapter.CheckRelayOrigin(ctx, t, b.origin) != nil || b.adapter.CheckRelayText(ctx, t, b.origin, b.original, "question", text) != nil {
		return job, ErrRelayDenied
	}
	view, err := b.store.readRule(ctx, tenant, t.ID)
	if err != nil || view.Rule == nil || view.Revision != t.Revision {
		return job, ErrRelayDenied
	}
	name, err := relayPlainText(view.Rule.Name)
	if err != nil || strings.ContainsAny(name, "【】") || strings.Contains(name, types.RedactedMemoryPlaceholder) {
		return job, ErrRelayDenied
	}
	return relayJob{target: t, name: name, question: text}, nil
}

// PrepareRelayBatch must run before registering this parent's runner and
// enqueueing. Caller owns the binding and calls Close even on stop or failure.
func (s *RelayStore) PrepareRelayBatch(ctx context.Context, o RelayOrigin, original string, deadline time.Time) (*RelayBatch, error) {
	return s.PrepareRelayBatchWithWait(ctx, o, original, deadline, 0)
}

// PrepareRelayBatchWithWait stores a per-request external wait. The supplied
// time is only an explicit hard deadline; zero does not invent a root limit.
func (s *RelayStore) PrepareRelayBatchWithWait(ctx context.Context, o RelayOrigin, original string, hardDeadline time.Time, wait time.Duration) (*RelayBatch, error) {
	b, err := s.planRelayBatch(ctx, o, original, hardDeadline, wait)
	if err != nil {
		return nil, err
	}
	if err = b.openTurns(ctx, hardDeadline, wait, false); err != nil {
		b.Close(ctx)
		return nil, err
	}
	return b, nil
}

// Resolve and authorize the entire roster before reserving a durable plan.
func (s *RelayStore) planRelayBatch(ctx context.Context, o RelayOrigin, original string, deadline time.Time, wait time.Duration) (*RelayBatch, error) {
	p := collaboration.FromContext(ctx)
	c := types.ChannelCollaborationFromContext(ctx)
	a, ok := s.auth.(MultiRelayAdapter)
	waitSeconds, waitErr := relayWaitSeconds(wait)
	if !ok || p == nil || p.Runtime == nil || p.Child != nil || p.Closing || c == nil || c.Reauthorize == nil ||
		c.Platform != "octo" || c.ChannelID != o.ChannelID || c.ScopeID != o.ScopeID || c.SessionID != o.SessionID || c.SenderID != o.UserID ||
		c.TenantID != p.Scope.TenantID || p.Scope.SessionID != o.SessionID || !validID(original) || waitErr != nil ||
		(deadline.IsZero() && waitSeconds == 0) ||
		(!deadline.IsZero() && (deadline.Unix() <= time.Now().Unix() || deadline.After(time.Now().Add(types.MaxCollaborationTimeoutSeconds*time.Second)))) {
		return nil, ErrRelayDenied
	}
	g, err := p.Runtime.Store.Read(ctx, p.Scope)
	if err != nil || !p.Runtime.IsLocal(g) || c.Reauthorize(ctx) != nil {
		return nil, ErrRelayDenied
	}
	source, err := a.LoadRelayInput(ctx, c.TenantID, o, original)
	if err != nil || source.Origin != o || source.LocalOnly || relayLocalOnly(source.Question) {
		return nil, ErrRelayDenied
	}
	in, err := a.LoadRelayBatch(ctx, c.TenantID, o, original)
	if err != nil || len(in.Products) < 1 || len(in.Products) > 3 {
		return nil, ErrRelayDenied
	}
	in.Products = slices.Clone(in.Products)
	b := &RelayBatch{store: s, adapter: a, binding: p, channel: c, origin: o, original: original, input: in, agent: source.AgentID, hard: deadline, wait: wait}
	b.compare = relayWantsComparison(source.Question)
	if err = b.verify(ctx); err != nil {
		return nil, err
	}
	jobs := make([]relayJob, len(in.Products))
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(4)
	for i, q := range in.Products {
		eg.Go(func() error {
			job, err := b.resolve(egCtx, q)
			if err != nil {
				return ErrRelayDenied
			}
			jobs[i] = job
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, ErrRelayDenied
	}
	seen := map[string]bool{}
	for _, job := range jobs {
		if seen[job.target.ID] {
			return nil, ErrRelayDenied
		}
		seen[job.target.ID] = true
		b.jobs = append(b.jobs, job)
	}
	return b, nil
}

// Close cancels outstanding non-ready work. Verified ready replies stay intact
// for recovery/reconciliation unless cancellation is explicitly requested.
func (b *RelayBatch) Close(ctx context.Context) {
	b.close(ctx, false)
}

func (b *RelayBatch) close(ctx context.Context, cancelReady bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, j := range b.jobs {
		if j.turn.ID == "" {
			continue
		}
		if !cancelReady {
			turn, err := b.store.Turn(ctx, b.input.Parent.TenantID, b.origin, j.turn.ID)
			if err != nil || turn.State == "ready" {
				continue
			}
		}
		_ = b.store.Advance(ctx, b.input.Parent.TenantID, b.origin, j.turn.ID, "cancelled", "", 0)
	}
}

func (b *RelayBatch) requests() []collaboration.SpawnRequest {
	key := singleRelayKey("local", b.input.Parent.TenantID, b.origin, b.original)
	out := []collaboration.SpawnRequest{{Key: key, Name: "relay_local", Query: key}}
	for i, j := range b.jobs {
		out = append(out, collaboration.SpawnRequest{Key: j.turn.RequestKey, Name: "relay_product_" + strconv.Itoa(i+1), Query: j.turn.RequestKey})
	}
	return out
}

// Spawn schedules authorized requests on the existing parent runtime.
func (b *RelayBatch) Spawn(ctx context.Context) error {
	if err := b.verify(ctx); err != nil {
		return err
	}
	p := b.binding
	_, err := p.Runtime.SpawnBatch(p.Context(ctx), p.Scope, b.requests())
	return err
}

func (b *RelayBatch) current(ctx context.Context, i int) error {
	if err := b.verify(ctx); err != nil {
		return err
	}
	j, err := b.resolve(ctx, b.input.Products[i])
	old := b.jobs[i]
	if err != nil || j.target.ID != old.target.ID || j.target.Revision != old.target.Revision || j.question != old.question {
		return ErrRelayDenied
	}
	return nil
}

// Run is dispatched only by the supplied local collaboration runtime. Do not
// fall through to an LLM runner for these children, even on failure.
func (b *RelayBatch) Run(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
	var empty collaboration.Result
	if w.Scope != b.input.Parent {
		return empty, ErrRelayDenied
	}
	if err := b.verify(ctx); err != nil {
		if relayStoppedBeforeDispatch(err) {
			return empty, errors.Join(collaboration.ErrStoppedBeforeDispatch, err)
		}
		return empty, ErrRelayDenied
	}
	g, err := b.binding.Runtime.Store.Read(ctx, w.Scope)
	if err != nil || w.Member.ID == "" || g.Requests[w.Run.Query] != w.Member.ID {
		return empty, ErrRelayDenied
	}
	for i, r := range b.requests() {
		if r.Name != w.Member.Name || r.Query != w.Run.Query {
			continue
		}
		if i == 0 {
			raw, err := b.adapter.ReadRelayLocal(ctx, w.Scope.TenantID, b.origin, b.original)
			if err != nil {
				return empty, ErrRelayDenied
			}
			text, err := localRelayMaterial(raw)
			if err != nil {
				return empty, err
			}
			b.mu.Lock()
			b.local = text
			b.mu.Unlock()
		} else if err := b.execute(ctx, i-1); err != nil {
			if errors.Is(err, ErrRelayNotSent) {
				if relayStoppedBeforeDispatch(err) {
					return empty, errors.Join(collaboration.ErrStoppedBeforeDispatch, err)
				}
				return empty, err
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return empty, err
			}
			return empty, ErrRelayDenied
		}
		return collaboration.Result{Answer: "ready"}, nil
	}
	return empty, ErrRelayDenied
}

func (b *RelayBatch) execute(ctx context.Context, i int) error {
	j := b.jobs[i]
	tenant := b.input.Parent.TenantID
	// Subscribe before polling so an inbound WS push hint wakes this loop
	// immediately. Wakeup hints are never trusted; every wake runs PollReplies.
	wakeThread, unsubThread := collaboration.SubscribeRemoteWakeup(j.child)
	defer unsubThread()
	wakeTurn, unsubTurn := collaboration.SubscribeRemoteWakeup(j.turn.ID)
	defer unsubTurn()
	delay := 250 * time.Millisecond
	for {
		if err := b.current(ctx, i); err != nil {
			return err
		}
		turn, err := b.store.Turn(ctx, tenant, b.origin, j.turn.ID)
		if err != nil {
			return err
		}
		deadline := turn.DeadlineTime()
		if turn.State != "ready" && !deadline.IsZero() && !time.Now().Before(deadline) {
			// Only this external request expires. The batch and sibling
			// requests keep their own confirmed clocks.
			if turn.State != "asking" && turn.State != "unknown" && turn.State != "delivering" {
				stop, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = b.store.Advance(stop, tenant, b.origin, turn.ID, "cancelled", "", 0)
				cancelStop()
			}
			return collaboration.RemoteDeadlineExceeded()
		}
		var stepCtx context.Context
		var cancel context.CancelFunc
		if deadline.IsZero() || turn.State == "ready" {
			stepCtx, cancel = context.WithCancel(ctx)
		} else {
			stepCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		switch turn.State {
		case "pending":
			err = b.store.Advance(stepCtx, tenant, b.origin, turn.ID, "asking", "", 0)
			if errors.Is(err, ErrRelayCapacity) {
				cancel()
				break
			}
			if err != nil {
				cancel()
				return err
			}
			ack, sendErr := b.adapter.AskRelayProduct(stepCtx, j.target, j.child, turn.RequestKey, j.question)
			state, err := b.store.singleReceipt(stepCtx, tenant, b.origin, turn.ID, "waiting", ack, sendErr)
			cancel()
			if err != nil || state.Status != "waiting" {
				if errors.Is(err, ErrRelayNotSent) {
					return err
				}
				return ErrRelayDenied
			}
			continue
		case "waiting", "ready":
			result, err := b.store.PollReplies(stepCtx, tenant, b.origin, turn.ID, b.adapter)
			cancel()
			if err != nil {
				if !deadline.IsZero() && !time.Now().Before(deadline) &&
					(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
					return collaboration.RemoteDeadlineExceeded()
				}
				return err
			}
			if result.Status == "ready" || result.Status == "clarification" {
				return nil
			}
			if result.Status == "timeout" {
				return collaboration.RemoteDeadlineExceeded()
			}
		default:
			cancel()
			return ErrRelayDenied
		}
		waitCtx := ctx
		var stopWait context.CancelFunc
		if !deadline.IsZero() {
			waitCtx, stopWait = context.WithDeadline(ctx, deadline)
		} else {
			waitCtx, stopWait = context.WithCancel(ctx)
		}
		timer := time.NewTimer(delay)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			stopWait()
			if !deadline.IsZero() && !time.Now().Before(deadline) {
				return collaboration.RemoteDeadlineExceeded()
			}
			return ctx.Err()
		case <-wakeThread:
			timer.Stop()
			stopWait()
			delay = 250 * time.Millisecond
		case <-wakeTurn:
			timer.Stop()
			stopWait()
			delay = 250 * time.Millisecond
		case <-timer.C:
			stopWait()
			delay = min(delay*2, 4*time.Second)
		}
	}
}
