// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"fmt"
	"math/big"
	"strconv"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// limit trips above both a share of a total and a number.
type limit struct {
	percent float64
	minimum int
}

func newLimit(percent float64, minimum int) (limit, error) {
	// Written this way round, NaN is refused too.
	if !(percent >= 0 && percent <= config.MaxLimitPercent) {
		return limit{}, fmt.Errorf("a limit must be from 0 to %d percent", config.MaxLimitPercent)
	}
	return limit{percent, minimum}, nil
}

// over reports whether count is above the limit. With a total of zero, only the
// minimum counts.
func (l limit) over(count, total int) bool {
	if count <= l.minimum {
		return false
	}
	// Exact, because floating point can put a count that is just at the limit
	// on either side of it.
	percent, _ := new(big.Rat).SetString(l.String())
	allowed := percent.Mul(percent, big.NewRat(int64(total), 100))
	return new(big.Rat).SetInt64(int64(count)).Cmp(allowed) > 0
}

// String returns the percentage as the settings write it, without the sign.
func (l limit) String() string {
	return strconv.FormatFloat(l.percent, 'f', -1, 64)
}
