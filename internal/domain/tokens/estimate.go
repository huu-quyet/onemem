// Package tokens holds the P0 token estimator.
package tokens

import "unicode/utf8"

// Estimate approximates a token count. Runes/4 keeps budget
// decisions deterministic without a tokenizer dependency.
func Estimate(s string) int {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return 1
	}
	v := n / 4
	if v < 1 {
		return 1
	}
	return v
}
