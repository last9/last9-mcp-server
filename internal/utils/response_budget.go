package utils

import "context"

type responseBudgetKey struct{}

// WithResponseBudget records the byte budget the server enforces on a tool's
// text result, so paginated tools can size pages to fit instead of being cut.
func WithResponseBudget(ctx context.Context, maxBytes int) context.Context {
	return context.WithValue(ctx, responseBudgetKey{}, maxBytes)
}

// ResponseBudget returns the budget set by WithResponseBudget, if any.
func ResponseBudget(ctx context.Context) (int, bool) {
	maxBytes, ok := ctx.Value(responseBudgetKey{}).(int)
	return maxBytes, ok && maxBytes > 0
}
