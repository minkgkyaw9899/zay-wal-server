package domain

// Delete-check reasons (BUSINESS_LOGIC 10.2), a closed list that is part of the API contract.
const (
	ReasonOutstandingAdvances = "outstanding_advances"
	ReasonFundNotZero         = "fund_not_zero"
	ReasonRecentActivity      = "recent_activity"
	ReasonOpenDues            = "open_dues"
)

// RecentActivityDays is the quiet period a Space needs before it can be deleted (10.2 item 2).
const RecentActivityDays = 15

// Figures are one person's ledger numbers since the last reset (read only, computed by the ledger engine).
type Figures struct{ Share, PaidIn, Balance, MonthShare int64 }

// DeleteFacts is what the delete rule needs. Fund and Advances come from the ledger engine,
// OwingMembers counts people (active or former) whose balance is below zero.
type DeleteFacts struct {
	Fund, Advances int64
	OwingMembers   int
	RecentActivity bool
}

// DeleteReasons applies BUSINESS_LOGIC 10.2 items 1 and 2 under the calendar month model:
//   - outstanding Advances,
//   - a Fund above zero (credit not yet closed out, a reset closes it),
//   - open dues: with no billing cycles the only thing that can still be owed is a negative balance,
//   - activity in the last 15 days.
//
// The order is stable. An empty list means deletion is allowed.
func DeleteReasons(f DeleteFacts) []string {
	out := []string{}
	if f.Advances > 0 {
		out = append(out, ReasonOutstandingAdvances)
	}
	if f.Fund > 0 {
		out = append(out, ReasonFundNotZero)
	}
	if f.RecentActivity {
		out = append(out, ReasonRecentActivity)
	}
	if f.OwingMembers > 0 {
		out = append(out, ReasonOpenDues)
	}
	return out
}

// ParseRoleInput reads the role of a role change body. "owner" is a locked value, not a validation error
// (spec Slice 4: any change to owner is 403 owner_role_locked). Anything else that is not editor or viewer is invalid.
func ParseRoleInput(s string) (Role, *Error) {
	switch Role(s) {
	case RoleEditor, RoleViewer:
		return Role(s), nil
	case RoleOwner:
		return "", ErrOwnerRoleLocked
	}
	return "", ErrValidation(map[string]string{"role": "invalid"})
}

// CheckRoleChange is the R-ROLE-5 table. It returns nil when the change is allowed.
//   - Any change to or from owner, and the Owner changing their own role: owner_role_locked.
//   - The Owner changes any other member between editor and viewer.
//   - Anyone else may only lower their OWN role (editor to viewer). Raising it, or touching another member, is forbidden.
//
// Setting the role a member already has is allowed and changes nothing.
func CheckRoleChange(actor Role, actorID, targetID string, current, next Role) *Error {
	if next == RoleOwner || current == RoleOwner {
		return ErrOwnerRoleLocked
	}
	if actor == RoleOwner {
		return nil
	}
	if actorID != targetID {
		return ErrForbidden
	}
	if current == next || (current == RoleEditor && next == RoleViewer) {
		return nil
	}
	return ErrForbidden
}
