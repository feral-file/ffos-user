package web3

import "time"

// SelectorForTest exposes the function selector so a test can assert the
// exact calldata a URL builds without re-implementing keccak.
func SelectorForTest(signature string) []byte { return selector(signature) }

// SetConfirmBudgetForTest sets every chain's confirm budget, so a test can
// spend it in milliseconds.
func SetConfirmBudgetForTest(r *Resolver, d time.Duration) {
	for _, c := range r.chains {
		c.confirmBudget = d
	}
}

// SetHeadBudgetForTest sets every chain's head-survey budget.
func SetHeadBudgetForTest(r *Resolver, d time.Duration) {
	for _, c := range r.chains {
		c.headBudget = d
	}
}

// CoolForTest puts endpoint ep of chain on cooldown, as a failed read would.
func CoolForTest(r *Resolver, chain uint64, ep string) {
	r.chains[chain].cool(ep)
}

// IsCoolingForTest reports whether endpoint ep of chain is on cooldown.
func IsCoolingForTest(r *Resolver, chain uint64, ep string) bool {
	c := r.chains[chain]
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.cooling[ep]
	return ok && c.now().Before(until)
}
