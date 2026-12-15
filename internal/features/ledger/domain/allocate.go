package domain

import (
	"errors"
	"math/bits"
	"sort"
)

// Allocate splits total by weights with the largest remainder rule (BUSINESS_LOGIC 7.2): every share
// is rounded down, then the leftover units go one by one to the largest fractional remainders. rank
// breaks ties, a lower rank wins. The shares sum exactly to total. A positive total with every
// weight zero is ErrNoMembers, so money never disappears (the caller decides the fallback).
// The products use 128-bit arithmetic, so large totals never overflow and nothing is a float.
func Allocate(total int64, weights []int64, rank []int) ([]int64, error) {
	if total < 0 || len(rank) != len(weights) {
		return nil, ErrInvalid
	}
	var wsum uint64
	for _, w := range weights {
		if w < 0 {
			return nil, ErrInvalid
		}
		next := wsum + uint64(w)
		if next < wsum {
			return nil, ErrOverflow
		}
		wsum = next
	}
	out := make([]int64, len(weights))
	if total == 0 {
		return out, nil
	}
	if wsum == 0 {
		return nil, ErrNoMembers // a positive total with nobody to charge must not vanish
	}
	rem := make([]uint64, len(weights))
	var given int64
	for i, w := range weights {
		hi, lo := bits.Mul64(uint64(total), uint64(w))
		// hi < wsum because w <= wsum and total fits 63 bits, so Div64 cannot panic.
		q, r := bits.Div64(hi, lo, wsum)
		if q > uint64(total) {
			return nil, ErrOverflow
		}
		out[i], rem[i] = int64(q), r
		given += int64(q)
	}
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		ia, ib := order[a], order[b]
		if rem[ia] != rem[ib] {
			return rem[ia] > rem[ib]
		}
		return rank[ia] < rank[ib]
	})
	left := total - given
	for _, i := range order {
		if left == 0 {
			break
		}
		if weights[i] == 0 {
			continue
		}
		out[i]++
		left--
	}
	if left != 0 {
		return nil, errors.New("allocation did not close")
	}
	return out, nil
}
