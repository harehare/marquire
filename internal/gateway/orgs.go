package gateway

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
)

// The gateway is shared by every organization, so each has a share of it: how many requests it may
// have in flight and how many it may send a second. Both are held in memory, so several gateways
// would each allow the full share.

// orgReload bounds how long a change of plan takes to be noticed.
const orgReload = 10 * time.Second

type orgState struct {
	limits   plan.Limits
	loadedAt time.Time
	inflight int
	// tokens and filled are a bucket refilled at the plan's rate, holding two seconds of it.
	tokens float64
	filled time.Time
}

type orgShares struct {
	mu   sync.Mutex
	orgs map[ids.OrgID]*orgState
}

func newOrgShares() *orgShares { return &orgShares{orgs: map[ids.OrgID]*orgState{}} }

// share returns the organization's state with limits no older than orgReload. A store that cannot
// be read leaves the last limits known; with none known there is no limit, as with the allowance.
func (g *Gateway) share(ctx context.Context, orgID ids.OrgID) *orgState {
	now := g.Now()
	g.shares.mu.Lock()

	st := g.shares.orgs[orgID]
	if st == nil {
		st = &orgState{}
		g.shares.orgs[orgID] = st
	}
	fresh := !st.loadedAt.IsZero() && now.Sub(st.loadedAt) < orgReload
	g.shares.mu.Unlock()

	if fresh {
		return st
	}

	org, err := g.Store.GetOrg(ctx, orgID)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: organization limits: plan lookup failed", "error", err)
		return st
	}
	limits := plan.For(org.Plan, org.LimitOverrides)

	g.shares.mu.Lock()
	defer g.shares.mu.Unlock()

	st.limits, st.loadedAt = limits, now

	return st
}

// takeRequest counts one request against the organization's rate. When there is no room it says
// how long until there is.
func (g *Gateway) takeRequest(ctx context.Context, orgID ids.OrgID) (ok bool, limit int, retryAfter time.Duration) {
	st := g.share(ctx, orgID)
	now := g.Now()
	g.shares.mu.Lock()
	defer g.shares.mu.Unlock()

	rate := st.limits.MaxRequestsPerSecond
	if rate <= 0 {
		return true, 0, 0
	}
	burst := float64(2 * rate)

	if st.filled.IsZero() {
		st.tokens = burst
	} else {
		st.tokens = math.Min(burst, st.tokens+now.Sub(st.filled).Seconds()*float64(rate))
	}
	st.filled = now

	if st.tokens < 1 {
		return false, rate, time.Duration((1 - st.tokens) / float64(rate) * float64(time.Second))
	}
	st.tokens--

	return true, rate, 0
}

// beginOrg takes one of the organization's places in flight; endOrg gives it back.
func (g *Gateway) beginOrg(ctx context.Context, orgID ids.OrgID) (ok bool, limit int) {
	st := g.share(ctx, orgID)
	g.shares.mu.Lock()
	defer g.shares.mu.Unlock()

	limit = st.limits.MaxConcurrentQueries
	if limit > 0 && st.inflight >= limit {
		return false, limit
	}
	st.inflight++

	return true, limit
}

func (g *Gateway) endOrg(orgID ids.OrgID) {
	g.shares.mu.Lock()
	defer g.shares.mu.Unlock()

	if st := g.shares.orgs[orgID]; st != nil {
		st.inflight--
	}
}

// pruneShares forgets organizations that have sent nothing for a while.
func (g *Gateway) pruneShares(now time.Time) {
	g.shares.mu.Lock()
	defer g.shares.mu.Unlock()

	for id, st := range g.shares.orgs {
		if st.inflight == 0 && now.Sub(st.loadedAt) >= g.StaleFor {
			delete(g.shares.orgs, id)
		}
	}
}
