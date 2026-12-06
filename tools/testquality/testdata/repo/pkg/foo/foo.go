package foo

// Live is covered by a test that asserts too little.
func Live(n int) int {
	if n > 10 {
		return 1
	}
	return 0
}

// Dead has no callers anywhere.
func Dead(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Uncovered is reachable but no test calls it.
func Uncovered(n int) int {
	return n + 1
}

// Box has a method, to exercise receiver naming.
type Box[T any] struct{ v T }

// Get returns the value.
func (b *Box[T]) Get() T { return b.v }
