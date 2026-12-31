package octo

import (
	"slices"
	"time"
)

const (
	defaultRelaySettleWait      = 400 * time.Millisecond
	defaultRelaySinglePollInit  = time.Second
	defaultRelaySinglePollMax   = 5 * time.Second
	defaultRelayMemberPollInit  = 250 * time.Millisecond
	defaultRelayMemberPollMax   = 4 * time.Second
	defaultProgressCoalesceTick = 800 * time.Millisecond
)

// adapterTestTimings holds optional per-adapter timing overrides for unit tests.
// In production Adapter.testTimings is always nil and all production defaults apply.
type adapterTestTimings struct {
	relaySettleWait      *time.Duration
	relaySinglePollInit  *time.Duration
	relaySinglePollMax   *time.Duration
	relayMemberPollInit  *time.Duration
	relayMemberPollMax   *time.Duration
	relaySeqBackoffs     []time.Duration
	relayGapBackoffs     []time.Duration
	groupProgressDelay   *time.Duration
	progressCoalesceTick *time.Duration
}

func (a *Adapter) ensureTestTimings() *adapterTestTimings {
	if a.testTimings == nil {
		a.testTimings = &adapterTestTimings{}
	}
	return a.testTimings
}

func (a *Adapter) setRelaySettleWaitForTest(d time.Duration) {
	if a == nil {
		return
	}
	a.ensureTestTimings().relaySettleWait = &d
}

func (a *Adapter) setRelaySinglePollBoundsForTest(initDelay, maxDelay time.Duration) {
	if a == nil {
		return
	}
	t := a.ensureTestTimings()
	t.relaySinglePollInit = &initDelay
	t.relaySinglePollMax = &maxDelay
}

func (a *Adapter) setRelayMemberPollBoundsForTest(initDelay, maxDelay time.Duration) {
	if a == nil {
		return
	}
	t := a.ensureTestTimings()
	t.relayMemberPollInit = &initDelay
	t.relayMemberPollMax = &maxDelay
}

func (a *Adapter) setRelaySeqBackoffsForTest(backoffs []time.Duration) {
	if a == nil {
		return
	}
	a.ensureTestTimings().relaySeqBackoffs = slices.Clone(backoffs)
}

func (a *Adapter) setRelayGapBackoffsForTest(backoffs []time.Duration) {
	if a == nil {
		return
	}
	a.ensureTestTimings().relayGapBackoffs = slices.Clone(backoffs)
}

func (a *Adapter) setGroupProgressDelayForTest(d time.Duration) {
	if a == nil {
		return
	}
	a.ensureTestTimings().groupProgressDelay = &d
}

func (a *Adapter) setProgressCoalesceIntervalForTest(d time.Duration) {
	if a == nil {
		return
	}
	a.ensureTestTimings().progressCoalesceTick = &d
}

func (a *Adapter) setReadBackoffsForTest(backoffs []time.Duration) {
	if a == nil || a.api == nil {
		return
	}
	a.api.readBackoffs = slices.Clone(backoffs)
}

func (a *Adapter) relaySettleWait() time.Duration {
	if a != nil && a.testTimings != nil && a.testTimings.relaySettleWait != nil {
		return *a.testTimings.relaySettleWait
	}
	return defaultRelaySettleWait
}

func (a *Adapter) relaySinglePollBounds() (time.Duration, time.Duration) {
	initDelay, maxDelay := defaultRelaySinglePollInit, defaultRelaySinglePollMax
	if a != nil && a.testTimings != nil {
		if a.testTimings.relaySinglePollInit != nil {
			initDelay = *a.testTimings.relaySinglePollInit
		}
		if a.testTimings.relaySinglePollMax != nil {
			maxDelay = *a.testTimings.relaySinglePollMax
		}
	}
	return initDelay, maxDelay
}

func (a *Adapter) relayMemberPollBounds() (time.Duration, time.Duration) {
	initDelay, maxDelay := defaultRelayMemberPollInit, defaultRelayMemberPollMax
	if a != nil && a.testTimings != nil {
		if a.testTimings.relayMemberPollInit != nil {
			initDelay = *a.testTimings.relayMemberPollInit
		}
		if a.testTimings.relayMemberPollMax != nil {
			maxDelay = *a.testTimings.relayMemberPollMax
		}
	}
	return initDelay, maxDelay
}

func (a *Adapter) seqReconcileBackoffs() []time.Duration {
	if a != nil && a.testTimings != nil && a.testTimings.relaySeqBackoffs != nil {
		return a.testTimings.relaySeqBackoffs
	}
	return relaySeqReconcileBackoffs
}

func (a *Adapter) gapRetryBackoffs() []time.Duration {
	if a != nil && a.testTimings != nil && a.testTimings.relayGapBackoffs != nil {
		return a.testTimings.relayGapBackoffs
	}
	return relayGapRetryBackoffs
}

func (a *Adapter) groupProgressWait() time.Duration {
	if a != nil && a.testTimings != nil && a.testTimings.groupProgressDelay != nil {
		return *a.testTimings.groupProgressDelay
	}
	if a != nil {
		a.wafMu.Lock()
		cfg := a.groupProgressDelayCfg
		a.wafMu.Unlock()
		if cfg != nil {
			return *cfg
		}
	}
	return groupProgressDelay
}

func (a *Adapter) progressCoalesceInterval() time.Duration {
	if a != nil && a.testTimings != nil && a.testTimings.progressCoalesceTick != nil && *a.testTimings.progressCoalesceTick > 0 {
		return *a.testTimings.progressCoalesceTick
	}
	return defaultProgressCoalesceTick
}
