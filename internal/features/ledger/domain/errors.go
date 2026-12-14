package domain

import "errors"

var (
	// ErrInvalid is a ledger input the engine cannot trust (negative amount, unknown member, duplicate seq).
	ErrInvalid = errors.New("ledger: invalid input")
	// ErrOverflow means a sum would pass int64. Amounts are capped far below this by the schema.
	ErrOverflow = errors.New("ledger: amount overflow")
	// ErrNoMembers means there is a cost but nobody to charge it to.
	ErrNoMembers = errors.New("ledger: no members")
	// ErrInvariant means a result broke a server assertion (13). It is a bug, never user input.
	ErrInvariant = errors.New("ledger: invariant broken")
)
