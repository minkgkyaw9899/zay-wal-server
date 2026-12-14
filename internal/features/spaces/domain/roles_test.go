package domain

import "testing"

// TestRRole5_Table walks every cell of the R-ROLE-5 table (BUSINESS_LOGIC 0.10, 0.11).
func TestRRole5_Table(t *testing.T) {
	const a, b = "a", "b"
	cases := []struct {
		name            string
		actor           Role
		actorID, target string
		cur, next       Role
		want            Code // "" means allowed
	}{
		{"owner lowers editor", RoleOwner, a, b, RoleEditor, RoleViewer, ""},
		{"owner raises viewer", RoleOwner, a, b, RoleViewer, RoleEditor, ""},
		{"owner same role is a no-op", RoleOwner, a, b, RoleEditor, RoleEditor, ""},
		{"owner on self is locked", RoleOwner, a, a, RoleOwner, RoleEditor, CodeOwnerRoleLocked},
		{"owner on self viewer is locked", RoleOwner, a, a, RoleOwner, RoleViewer, CodeOwnerRoleLocked},
		{"nobody becomes owner", RoleOwner, a, b, RoleEditor, RoleOwner, CodeOwnerRoleLocked},
		{"editor lowers self", RoleEditor, a, a, RoleEditor, RoleViewer, ""},
		{"editor cannot touch another", RoleEditor, a, b, RoleViewer, RoleEditor, CodeForbidden},
		{"editor cannot lower another", RoleEditor, a, b, RoleEditor, RoleViewer, CodeForbidden},
		{"viewer cannot raise self", RoleViewer, a, a, RoleViewer, RoleEditor, CodeForbidden},
		{"viewer stays viewer", RoleViewer, a, a, RoleViewer, RoleViewer, ""},
		{"editor cannot take owner", RoleEditor, a, a, RoleEditor, RoleOwner, CodeOwnerRoleLocked},
		{"editor cannot change the owner", RoleEditor, a, b, RoleOwner, RoleViewer, CodeOwnerRoleLocked},
		{"viewer cannot change the owner", RoleViewer, a, b, RoleOwner, RoleEditor, CodeOwnerRoleLocked},
	}
	for _, c := range cases {
		err := CheckRoleChange(c.actor, c.actorID, c.target, c.cur, c.next)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.want != "" && (err == nil || err.Code != c.want):
			t.Errorf("%s: want %s got %v", c.name, c.want, err)
		}
	}
}

func TestParseRoleInput(t *testing.T) {
	if r, err := ParseRoleInput("editor"); err != nil || r != RoleEditor {
		t.Fatal(r, err)
	}
	if r, err := ParseRoleInput("viewer"); err != nil || r != RoleViewer {
		t.Fatal(r, err)
	}
	if _, err := ParseRoleInput("owner"); err == nil || err.Code != CodeOwnerRoleLocked {
		t.Fatal("owner must be locked, not a validation error", err)
	}
	for _, bad := range []string{"", "admin", "Editor", "collector"} {
		if _, err := ParseRoleInput(bad); err == nil || err.Code != CodeValidation {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestL21_DeleteReasonsOrderAndEmpty(t *testing.T) {
	if got := DeleteReasons(DeleteFacts{}); got == nil || len(got) != 0 {
		t.Fatalf("want empty non nil list, got %#v", got)
	}
	got := DeleteReasons(DeleteFacts{Fund: 1, Advances: 1, OwingMembers: 2, RecentActivity: true})
	want := []string{ReasonOutstandingAdvances, ReasonFundNotZero, ReasonRecentActivity, ReasonOpenDues}
	if len(got) != 4 {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
}
