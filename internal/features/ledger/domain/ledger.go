package domain

import "sort"

// Funding is where an expense is paid from (BUSINESS_LOGIC 5.2, R-FUND-1, R-FUND-2).
type Funding string

const (
	FundingFund     Funding = "FUND"
	FundingPersonal Funding = "PERSONAL"
)

// Window is one stay of a person in the Space. To is inclusive (the leave date is still charged,
// 9.3). A person who left and rejoined has two windows. IDs are user ids.
type Window struct{ From, To Day }

// Member is a person who is or was in the Space, with every stay.
type Member struct {
	ID      string
	Windows []Window
}

// Expense is one cost. Deleted ones are kept in the input and ignored, so a restore is a flag change.
type Expense struct {
	ID      string
	Seq     int64 // recording order, never changes on edit (6.2)
	Amount  int64
	Funding Funding
	PayerID string
	Date    Day
	Deleted bool
}

// TopUp is cash a collector recorded from a member.
type TopUp struct {
	ID       string
	Seq      int64
	MemberID string
	Amount   int64
	Date     Day
}

// Mark is an explicit attendance choice for one person and day. No mark means present (7.1).
type Mark struct {
	MemberID string
	Day      Day
	Present  bool
}

// Reset is the last balance reset (6.3). Only entries recorded after it (higher Seq) are in the
// running balance, and shares count person-days from Date.
type Reset struct {
	Seq  int64
	Date Day
}

// Ledger is everything the engine needs, read by the adapter in one consistent snapshot.
type Ledger struct {
	Members  []Member
	Expenses []Expense
	TopUps   []TopUp
	Marks    []Mark
	Reset    *Reset
}

// Status is the cost status card (7.5). Over and Left are never both above 0.
type Status struct {
	Available int64 // all top-ups since the last reset
	Spent     int64 // all costs since the last reset
	Over      int64 // outstanding Advances
	Left      int64 // the Fund, only when Over is 0
}

// MemberFigures are one person's numbers. Share, PaidIn and Balance are since the last reset
// (7.3). MonthShare is the requested calendar month only, by expense date (7.2).
type MemberFigures struct {
	ID         string
	Share      int64
	PaidIn     int64
	Balance    int64
	MonthShare int64
}

// MonthTotals are the requested month's spending and top-ups by their dates (R-HIST-1).
type MonthTotals struct{ Spent, TopUps int64 }

// Result is the derived state. Nothing here is stored: it is recomputed from the ledger (13).
type Result struct {
	Status   Status
	Fund     int64  // F
	Advances int64  // AO
	Owed     []Owed // outstanding Advances, oldest first (R-FUND-3)
	Members  []MemberFigures
	Month    MonthTotals
}

type advance struct {
	lender string
	left   int64
}

// Owed is an outstanding Advance: money a member spent from their own pocket that the Fund has not repaid.
type Owed struct {
	LenderID string
	Amount   int64
}

type entry struct {
	seq int64
	exp *Expense
	top *TopUp
}

// Compute replays the ledger since the last reset and derives the Fund, Advances, status, shares and
// balances. today is the current day in the Space timezone: a month is read up to today, so a member
// is not charged for days that have not happened. month selects MonthShare and Month totals.
// It checks the server assertions of BUSINESS_LOGIC 13 and returns ErrInvariant if one breaks.
func Compute(l Ledger, today Day, month Month) (Result, error) {
	idx := make(map[string]int, len(l.Members))
	for i, mem := range l.Members {
		idx[mem.ID] = i
	}
	if err := validate(l, idx); err != nil {
		return Result{}, err
	}

	// Entries in the running balance: recorded after the last reset, deleted expenses ignored.
	var cut int64
	if l.Reset != nil {
		cut = l.Reset.Seq
	}
	var entries []entry
	for i := range l.Expenses {
		e := &l.Expenses[i]
		if !e.Deleted && e.Seq > cut {
			entries = append(entries, entry{seq: e.Seq, exp: e})
		}
	}
	for i := range l.TopUps {
		t := &l.TopUps[i]
		if t.Seq > cut {
			entries = append(entries, entry{seq: t.Seq, top: t})
		}
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].seq < entries[b].seq })

	var (
		fund, spent, topped int64
		queue               []*advance // outstanding Advances, oldest first (R-FUND-3)
		paid                = make([]int64, len(l.Members))
		err                 error
	)
	for _, en := range entries {
		switch {
		case en.exp != nil:
			a := en.exp.Amount
			if spent, err = add(spent, a); err != nil {
				return Result{}, err
			}
			if en.exp.Funding == FundingFund { // R-FUND-1
				fromFund := min(a, fund)
				fund -= fromFund
				if short := a - fromFund; short > 0 {
					queue = append(queue, &advance{lender: en.exp.PayerID, left: short})
				}
			} else { // R-FUND-2
				queue = append(queue, &advance{lender: en.exp.PayerID, left: a})
			}
		default:
			x := en.top.Amount
			if topped, err = add(topped, x); err != nil {
				return Result{}, err
			}
			if paid[idx[en.top.MemberID]], err = add(paid[idx[en.top.MemberID]], x); err != nil {
				return Result{}, err
			}
			rest := x // R-FUND-3: Advances first, oldest first, then the Fund
			for len(queue) > 0 && rest > 0 {
				pay := min(rest, queue[0].left)
				queue[0].left -= pay
				rest -= pay
				if queue[0].left == 0 {
					queue = queue[1:]
				}
			}
			if fund, err = add(fund, rest); err != nil {
				return Result{}, err
			}
		}
	}
	var ao int64
	for _, a := range queue {
		ao += a.left // each is bounded by an expense amount already summed without overflow
	}

	res := Result{Fund: fund, Advances: ao, Members: make([]MemberFigures, len(l.Members)),
		Status: Status{Available: topped, Spent: spent, Over: ao}}
	for _, a := range queue {
		res.Owed = append(res.Owed, Owed{LenderID: a.lender, Amount: a.left})
	}
	if ao == 0 {
		res.Status.Left = fund
	}
	for i, mem := range l.Members {
		res.Members[i].ID = mem.ID
		res.Members[i].PaidIn = paid[i]
	}

	// Shares since the last reset, month by month (7.2): pools are the in-scope expenses by date.
	pools := map[Month]int64{}
	for _, en := range entries {
		if en.exp != nil {
			mo := en.exp.Date.Month()
			if pools[mo], err = add(pools[mo], en.exp.Amount); err != nil {
				return Result{}, err
			}
		}
	}
	marks := presenceMarks(l.Marks)
	for mo, pool := range pools {
		from := mo.First()
		if l.Reset != nil && l.Reset.Date > from {
			from = l.Reset.Date
		}
		part, err := monthShares(l.Members, marks, pool, mo, from, min(mo.Last(), today))
		if err != nil {
			return Result{}, err
		}
		for i, s := range part {
			if res.Members[i].Share, err = add(res.Members[i].Share, s); err != nil {
				return Result{}, err
			}
		}
	}

	// The requested month by date alone, not cut by a reset: used for the History month row.
	var monthPool int64
	for i := range l.Expenses {
		e := &l.Expenses[i]
		if !e.Deleted && e.Date.Month() == month {
			if monthPool, err = add(monthPool, e.Amount); err != nil {
				return Result{}, err
			}
		}
	}
	for i := range l.TopUps {
		if t := &l.TopUps[i]; t.Date.Month() == month {
			if res.Month.TopUps, err = add(res.Month.TopUps, t.Amount); err != nil {
				return Result{}, err
			}
		}
	}
	res.Month.Spent = monthPool
	part, err := monthShares(l.Members, marks, monthPool, month, month.First(), min(month.Last(), today))
	if err != nil {
		return Result{}, err
	}
	for i, s := range part {
		res.Members[i].MonthShare = s
	}

	for i := range res.Members {
		res.Members[i].Balance = res.Members[i].PaidIn - res.Members[i].Share
	}
	if err := assert(res); err != nil {
		return Result{}, err
	}
	return res, nil
}

// assert checks the server assertions of BUSINESS_LOGIC 13 and 17.7.
func assert(r Result) error {
	if r.Fund < 0 || r.Advances < 0 {
		return ErrInvariant
	}
	var balances, shares int64
	for _, f := range r.Members {
		balances += f.Balance
		shares += f.Share
	}
	if balances != r.Fund-r.Advances || shares != r.Status.Spent || (r.Status.Over > 0 && r.Status.Left > 0) {
		return ErrInvariant
	}
	return nil
}

func validate(l Ledger, idx map[string]int) error {
	seen := map[int64]bool{}
	for _, e := range l.Expenses {
		if e.Amount <= 0 || (e.Funding != FundingFund && e.Funding != FundingPersonal) || seen[e.Seq] {
			return ErrInvalid
		}
		if _, ok := idx[e.PayerID]; !ok {
			if len(l.Members) == 0 {
				return ErrNoMembers
			}
			return ErrInvalid
		}
		seen[e.Seq] = true
	}
	for _, t := range l.TopUps {
		if t.Amount <= 0 || seen[t.Seq] {
			return ErrInvalid
		}
		if _, ok := idx[t.MemberID]; !ok {
			return ErrInvalid
		}
		seen[t.Seq] = true
	}
	for _, mk := range l.Marks {
		if _, ok := idx[mk.MemberID]; !ok {
			return ErrInvalid
		}
	}
	return nil
}

func presenceMarks(marks []Mark) map[markKey]bool {
	out := make(map[markKey]bool, len(marks))
	for _, mk := range marks {
		out[markKey{mk.MemberID, mk.Day}] = mk.Present
	}
	return out
}

type markKey struct {
	id  string
	day Day
}

// monthShares allocates one month's pool by person-days between from and to inclusive (7.1, 7.2).
// Nobody present on any day: equal split among the people who were in the Space that month, or
// everyone if none were. The tie rank is join date, then member id.
func monthShares(members []Member, marks map[markKey]bool, pool int64, mo Month, from, to Day) ([]int64, error) {
	out := make([]int64, len(members))
	if pool == 0 {
		return out, nil
	}
	if len(members) == 0 {
		return nil, ErrNoMembers
	}
	pd := make([]int64, len(members))
	var total int64
	for i, mem := range members {
		for day := from; day <= to; day++ {
			if inWindow(mem.Windows, day) && presentOn(marks, mem.ID, day) {
				pd[i]++
			}
		}
		total += pd[i]
	}
	if total == 0 {
		for i, mem := range members {
			if overlaps(mem.Windows, mo.First(), mo.Last()) {
				pd[i] = 1
				total++
			}
		}
		if total == 0 {
			for i := range pd {
				pd[i] = 1
			}
		}
	}
	return Allocate(pool, pd, tieRanks(members))
}

func presentOn(marks map[markKey]bool, id string, day Day) bool {
	p, ok := marks[markKey{id, day}]
	return !ok || p
}

func inWindow(ws []Window, day Day) bool {
	for _, w := range ws {
		if day >= w.From && day <= w.To {
			return true
		}
	}
	return false
}

func overlaps(ws []Window, from, to Day) bool {
	for _, w := range ws {
		if w.From <= to && w.To >= from {
			return true
		}
	}
	return false
}

// tieRanks orders members by earliest join date, then id (7.2).
func tieRanks(members []Member) []int {
	join := func(m Member) Day {
		first := NoEnd
		for _, w := range m.Windows {
			first = min(first, w.From)
		}
		return first
	}
	order := make([]int, len(members))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		ja, jb := join(members[order[a]]), join(members[order[b]])
		if ja != jb {
			return ja < jb
		}
		return members[order[a]].ID < members[order[b]].ID
	})
	rank := make([]int, len(members))
	for r, i := range order {
		rank[i] = r
	}
	return rank
}

func add(a, b int64) (int64, error) {
	if b > 0 && a > (1<<63-1)-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}
