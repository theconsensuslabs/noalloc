//go:build !boundedstrict

package bounded

// strictSet makes a Set that does not fit panic. Build with -tags
// boundedstrict to turn it on.
const strictSet = false
