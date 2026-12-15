// Package domain holds the requests rules of BUSINESS_LOGIC 9.2, 9.2a, 10.2, 10.3 and the owner decisions of
// 0.11 as pure functions: who may vote, how many approvals are needed, and when a request is decided.
// It imports only the standard library.
package domain

import (
	"regexp"
	"strings"
	"time"
)

type Type string

const (
	TypeRemoval           Type = "removal"
	TypeDeleteSpace       Type = "delete_space"
	TypeOwnershipTransfer Type = "ownership_transfer"
	// TypeExpenseDelete is an Editor's delete of an expense (owner decision 2026-12-14, 0.11 item 5).
	TypeExpenseDelete Type = "expense_delete"
)

func (t Type) Valid() bool {
	return t == TypeRemoval || t == TypeDeleteSpace || t == TypeOwnershipTransfer || t == TypeExpenseDelete
}

type Status string

const (
	StatusOpen      Status = "open"
	StatusApproved  Status = "approved"
	StatusRejected  Status = "rejected"
	StatusExpired   Status = "expired"
	StatusCancelled Status = "cancelled"
)

type Vote string

const (
	VoteApprove Vote = "approve"
	VoteReject  Vote = "reject"
)

type Role string

const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleViewer Role = "viewer"
)

// Close reasons. They are stored as a code in space_requests.reason and sent to clients as is.
const (
	ReasonOwnerRejected    = "owner_rejected"
	ReasonRejected         = "rejected"
	ReasonExpired          = "expired"
	ReasonRequesterCancel  = "requester_cancelled"
	ReasonDeleteBlocked    = "delete_blocked"
	ReasonOwnerRoleLocked  = "owner_role_locked" // the target became Owner after the removal was opened
	ReasonNoVoters         = "no_voters"
	ReasonRequesterLeft    = "requester_left"
	ReasonTargetLeft       = "target_left"
	ReasonVersionConflict  = "version_conflict"
	ReasonPeriodLocked     = "period_locked"
	ReasonExpenseNotActive = "expense_not_active"
)

// Lifetimes: 48 hours for a removal [DEFAULT 9.2], 7 days for the others (10.2, 10.3). A finished request stays listed 30 days (9.2a).
const (
	RemovalTTL    = 48 * time.Hour
	DefaultTTL    = 7 * 24 * time.Hour
	ClosedVisible = 30 * 24 * time.Hour
)

func TTL(t Type) time.Duration {
	if t == TypeRemoval {
		return RemovalTTL
	}
	return DefaultTTL
}

// Member is an active member of the Space.
type Member struct {
	ID       string
	Role     Role
	JoinedAt time.Time
}

// Request is the stored request. Only the fields the rules need.
type Request struct {
	ID              string
	SpaceID         string
	Type            Type
	Status          Status
	RequestedBy     string
	TargetID        string // removal and ownership_transfer
	TargetExpenseID string // expense_delete
	ExpenseVersion  int    // expense_delete
	CreatedAt       time.Time
	ExpiresAt       time.Time
	ClosedAt        *time.Time
	Reason          string
	NeededFinal     *int
}

func (r Request) Open() bool { return r.Status == StatusOpen }

// Voters returns the ids that may vote on r, in the order of active.
//   - removal: every active member except the target (9.2).
//   - delete_space: every active member except the requester, the Owner (10.2).
//   - ownership_transfer: only the target (10.3).
//   - expense_delete: Owners and Editors except the requester (0.11 item 5).
func Voters(r Request, active []Member) []string {
	out := []string{}
	for _, m := range active {
		switch r.Type {
		case TypeRemoval:
			if m.ID != r.TargetID {
				out = append(out, m.ID)
			}
		case TypeDeleteSpace:
			if m.ID != r.RequestedBy {
				out = append(out, m.ID)
			}
		case TypeOwnershipTransfer:
			if m.ID == r.TargetID {
				out = append(out, m.ID)
			}
		case TypeExpenseDelete:
			if m.ID != r.RequestedBy && (m.Role == RoleOwner || m.Role == RoleEditor) {
				out = append(out, m.ID)
			}
		}
	}
	return out
}

// Needed is the approvals a request needs given n voters. Removal is a strict majority (1 voter needs 1,
// 2 voters need 2), delete_space needs every voter, the others need one.
func Needed(t Type, n int) int {
	switch t {
	case TypeRemoval:
		return n/2 + 1
	case TypeDeleteSpace:
		return n
	}
	return 1
}

// OwnerActsAlone reports whether a request started by the Owner completes at once with no votes
// (owner decision 2026-12-14, 0.11 item 2). Ownership transfer is excluded: the target must accept.
func OwnerActsAlone(t Type, requester Role) bool {
	return requester == RoleOwner && (t == TypeRemoval || t == TypeDeleteSpace || t == TypeExpenseDelete)
}

type Decision int

const (
	Pending Decision = iota
	Approved
	Rejected
)

// Tally is the live count of an open request. Only votes of current voters count.
type Tally struct {
	Voters      int
	Approvals   int
	Rejections  int
	Needed      int
	Decision    Decision
	CloseReason string // for Rejected
}

// Evaluate counts the votes of the current voters and decides.
//
//   - Approved when approvals reach needed (so a delete_space with no other member is approved at once).
//   - Rejected when approvals can no longer reach needed (this covers one rejection of delete_space or a transfer,
//     and a removal whose majority became impossible).
//   - A rejection by the Owner who is a voter rejects a removal or an expense delete at once, reason owner_rejected
//     (9.2: the Owner can block a removal unless the Owner is the target, who is not a voter).
func Evaluate(r Request, active []Member, votes map[string]Vote) Tally {
	voters := Voters(r, active)
	owner := ""
	for _, m := range active {
		if m.Role == RoleOwner {
			owner = m.ID
		}
	}
	t := Tally{Voters: len(voters), Needed: Needed(r.Type, len(voters))}
	for _, id := range voters {
		switch votes[id] {
		case VoteApprove:
			t.Approvals++
		case VoteReject:
			t.Rejections++
		}
	}
	undecided := t.Voters - t.Approvals - t.Rejections
	switch {
	case t.Approvals >= t.Needed:
		t.Decision = Approved
	case t.Voters == 0:
		t.Decision, t.CloseReason = Rejected, ReasonNoVoters
	case votes[owner] == VoteReject && owner != "" && isVoter(voters, owner) && (r.Type == TypeRemoval || r.Type == TypeExpenseDelete):
		t.Decision, t.CloseReason = Rejected, ReasonOwnerRejected
	case t.Approvals+undecided < t.Needed:
		t.Decision, t.CloseReason = Rejected, ReasonRejected
	}
	return t
}

func isVoter(voters []string, id string) bool {
	for _, v := range voters {
		if v == id {
			return true
		}
	}
	return false
}

// CanVote is the canVote field: the request is open, the caller is a voter, and has not rejected yet.
// A voter who approved may still switch to reject (9.2a), never the other way.
func CanVote(r Request, me string, active []Member, votes map[string]Vote) bool {
	return r.Open() && isVoter(Voters(r, active), me) && votes[me] != VoteReject
}

// CanCast reports whether me may cast v now. The same vote twice, and approve after reject, are refused (already_voted).
func CanCast(prev Vote, next Vote) bool {
	switch {
	case prev == "":
		return next == VoteApprove || next == VoteReject
	case prev == VoteApprove:
		return next == VoteReject
	}
	return false
}

// Expired reports a request past its time.
func Expired(r Request, now time.Time) bool { return r.Open() && !now.Before(r.ExpiresAt) }

// VisibleClosed reports whether a finished request is still listed (30 days after it closed).
func VisibleClosed(r Request, now time.Time) bool {
	return !r.Open() && r.ClosedAt != nil && now.Sub(*r.ClosedAt) <= ClosedVisible
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ParseUUID returns the lower-case form of any UUID, or false.
func ParseUUID(s string) (string, bool) {
	if !uuidShape.MatchString(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

// ParseClientID accepts only a UUID v4 for the idempotent create id.
func ParseClientID(s string) (string, bool) {
	id, ok := ParseUUID(s)
	if !ok || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		return "", false
	}
	return id, true
}
