package usecase

import "github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"

// Person is a member reference in a reply. Names are personal data: never logged.
type Person struct{ ID, DisplayName string }

// ExpenseView is the Expense of features/ledger/spec.md.
type ExpenseView struct {
	ID            string
	Amount        int64
	FundingSource string
	Payer         Person
	Date          string
	Note          string
	CreatedBy     Person
	Version       int
	Deleted       bool
	CreatedAt     string
	UpdatedAt     string
}

// TopUpView is the TopUp of features/ledger/spec.md.
type TopUpView struct {
	ID         string
	Member     Person
	Amount     int64
	Date       string
	RecordedBy Person
}

// DayMemberView is one row of the Day object.
type DayMemberView struct {
	ID          string
	DisplayName string
	IsMe        bool
	Present     bool
	Share       int64
}

// DayDetail is the Day of features/ledger/spec.md.
type DayDetail struct {
	Date         string
	Total        int64
	PresentCount int
	PerPerson    int64
	Members      []DayMemberView
}

// DayTotal is one row of summary.days.
type DayTotal struct {
	Date  string
	Total int64
	Count int
}

// ResetView is summary.lastReset.
type ResetView struct {
	Date string
	Left int64
	Over int64
	Note string
}

// MeView is summary.me (7.5): figures since the last reset, MonthCost for the requested month.
type MeView struct {
	YourCost  int64
	PaidIn    int64
	OverBy    int64
	Credit    int64
	MonthCost int64
}

// PeriodView is summary.period.
type PeriodView struct {
	Month        string
	StartDate    string
	EndDate      string
	EditableFrom string
}

// SummaryView is the summary every write answers with (features/ledger/spec.md Slice 3).
type SummaryView struct {
	Period    PeriodView
	Status    domain.Status
	Month     domain.MonthTotals
	Me        MeView
	Days      []DayTotal
	LastReset *ResetView
}

// ExpenseResult, TopUpResult and AttendanceResult are the write replies. Created is false for a replay.
type ExpenseResult struct {
	Expense ExpenseView
	Summary SummaryView
	Created bool
}

type TopUpResult struct {
	TopUp   TopUpView
	Summary SummaryView
	Created bool
}

type AttendanceResult struct {
	Day     DayDetail
	Summary SummaryView
}
