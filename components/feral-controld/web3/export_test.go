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
