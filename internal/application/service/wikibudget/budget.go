// Package wikibudget allocates a Wiki model's context window.
package wikibudget

// Split returns input and output token limits and whether the window was unknown.
// The caller supplies a positive Wiki output limit.
func Split(window, maxOutput, wikiLimit int) (input, output int, fallback bool) {
	fallback = window <= 0
	if fallback {
		window = 32768
	}
	// Reserve a quarter for output (bounded by provider and Wiki caps) and
	// another 10% for tokenizer differences and provider framing.
	output = min(wikiLimit, max(1, window/4))
	if maxOutput > 0 {
		output = min(output, maxOutput)
	}
	return max(0, window-output-max(1, window/10)), output, fallback
}
