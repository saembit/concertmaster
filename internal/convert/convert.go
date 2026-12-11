// Package convert holds small checked numeric conversions for wire types.
package convert

import "math"

// Int32 converts v to int32, clamping at the int32 range instead of wrapping
func Int32(v int) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}
