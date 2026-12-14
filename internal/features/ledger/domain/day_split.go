package domain

// DayMember is one person's part of one day (features/ledger/spec.md Day).
type DayMember struct {
	ID      string
	Present bool
	Share   int64
}

// DayView is the informational split of one day (6.6, 7.1): the day's total shared equally among the
// people present that day, largest remainder, sums exactly to the total. It never changes balances.
type DayView struct {
	Date         Day
	Total        int64
	PresentCount int
	PerPerson    int64
	Members      []DayMember
}

// SplitDay builds the view for one day. Only people inside a membership window on that day are
// listed. Deleted expenses are not counted. With nobody present every share is zero.
func SplitDay(l Ledger, day Day) (DayView, error) {
	var total int64
	var err error
	for _, e := range l.Expenses {
		if !e.Deleted && e.Date == day {
			if total, err = add(total, e.Amount); err != nil {
				return DayView{}, err
			}
		}
	}
	marks := presenceMarks(l.Marks)
	ranks := tieRanks(l.Members)
	view := DayView{Date: day, Total: total}
	var weights []int64
	var rank []int
	for i, mem := range l.Members {
		if !inWindow(mem.Windows, day) {
			continue
		}
		present := presentOn(marks, mem.ID, day)
		w := int64(0)
		if present {
			w = 1
			view.PresentCount++
		}
		weights = append(weights, w)
		rank = append(rank, ranks[i])
		view.Members = append(view.Members, DayMember{ID: mem.ID, Present: present})
	}
	if view.PresentCount == 0 {
		return view, nil
	}
	shares, err := Allocate(total, weights, rank)
	if err != nil {
		return DayView{}, err
	}
	for i := range view.Members {
		view.Members[i].Share = shares[i]
		view.PerPerson = max(view.PerPerson, shares[i])
	}
	return view, nil
}
