// Package http holds the Echo handlers and DTOs for the ledger write endpoints.
package http

import (
	nethttp "net/http"
	"strconv"

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/ledger/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

type Handler struct{ svc *usecase.Service }

func New(svc *usecase.Service) *Handler { return &Handler{svc: svc} }

// Register mounts the routes. auth is the access-token middleware, attached per route so unknown paths
// and wrong methods still get the plain 404 and 405 envelopes.
func (h *Handler) Register(e *echo.Echo, auth echo.MiddlewareFunc) {
	const base = "/v1/spaces/:id"
	e.POST(base+"/expenses", h.createExpense, auth)
	e.POST(base+"/expenses/:expenseId/update", h.updateExpense, auth)
	e.POST(base+"/expenses/:expenseId/delete", h.deleteExpense, auth)
	e.POST(base+"/expenses/:expenseId/restore", h.restoreExpense, auth)
	e.POST(base+"/topups", h.recordTopUp, auth)
	e.POST(base+"/days/:date/attendance", h.setAttendance, auth)
	e.GET(base+"/activity", h.activity, auth)
	// Reads: any active member, no write limit (each is bounded by the database and a 5 s deadline).
	e.GET(base+"/summary", h.summary, auth)
	e.GET(base+"/members", h.members, auth)
	e.GET(base+"/expenses", h.expenses, auth)
	e.GET(base+"/topups", h.topUps, auth)
	e.GET(base+"/days", h.days, auth)
	e.GET(base+"/days/:date", h.day, auth)
	e.GET(base+"/history", h.history, auth)
	e.POST(base+"/reset", h.reset, auth)
}

// ---- request DTOs. Fields are plain types: the use case owns validation and answers fields maps. ----

type createExpenseReq struct {
	ID            string `json:"id" validate:"omitempty,max=64"`
	Amount        int64  `json:"amount"`
	FundingSource string `json:"fundingSource" validate:"omitempty,max=16"`
	PayerID       string `json:"payerId" validate:"omitempty,max=64"`
	Date          string `json:"date" validate:"omitempty,max=16"`
	Note          string `json:"note" validate:"omitempty,max=2000"`
}

type updateExpenseReq struct {
	Version       int    `json:"version"`
	Amount        int64  `json:"amount"`
	FundingSource string `json:"fundingSource" validate:"omitempty,max=16"`
	PayerID       string `json:"payerId" validate:"omitempty,max=64"`
	Date          string `json:"date" validate:"omitempty,max=16"`
	Note          string `json:"note" validate:"omitempty,max=2000"`
}

type versionReq struct {
	Version int `json:"version"`
}

type topUpReq struct {
	ID       string `json:"id" validate:"omitempty,max=64"`
	MemberID string `json:"memberId" validate:"max=64"`
	Amount   int64  `json:"amount"`
	Date     string `json:"date" validate:"omitempty,max=16"`
}

type attendanceReq struct {
	MemberID string `json:"memberId" validate:"required,max=64"`
	Present  *bool  `json:"present" validate:"required"`
}

// ---- response DTOs (features/ledger/spec.md) ----

type personResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

type expenseResp struct {
	ID            string     `json:"id"`
	Amount        int64      `json:"amount"`
	FundingSource string     `json:"fundingSource"`
	Allocation    string     `json:"allocation"`
	Payer         personResp `json:"payer"`
	Date          string     `json:"date"`
	Note          string     `json:"note"`
	CreatedBy     personResp `json:"createdBy"`
	Version       int        `json:"version"`
	Deleted       bool       `json:"deleted"`
	CreatedAt     string     `json:"createdAt"`
	UpdatedAt     string     `json:"updatedAt"`
}

func toPerson(p usecase.Person) personResp { return personResp{ID: p.ID, DisplayName: p.DisplayName} }

func toExpense(e usecase.ExpenseView) expenseResp {
	return expenseResp{ID: e.ID, Amount: e.Amount, FundingSource: e.FundingSource, Allocation: "SHARED", Payer: toPerson(e.Payer),
		Date: e.Date, Note: e.Note, CreatedBy: toPerson(e.CreatedBy), Version: e.Version, Deleted: e.Deleted,
		CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt}
}

type topUpResp struct {
	ID         string     `json:"id"`
	Member     personResp `json:"member"`
	Amount     int64      `json:"amount"`
	Date       string     `json:"date"`
	RecordedBy personResp `json:"recordedBy"`
}

type dayMemberResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	IsMe        bool   `json:"isMe"`
	Present     bool   `json:"present"`
	Share       int64  `json:"share"`
}

type dayResp struct {
	Date         string          `json:"date"`
	Total        int64           `json:"total"`
	PresentCount int             `json:"presentCount"`
	PerPerson    int64           `json:"perPerson"`
	Members      []dayMemberResp `json:"members"`
}

func toDay(d usecase.DayDetail) dayResp {
	out := dayResp{Date: d.Date, Total: d.Total, PresentCount: d.PresentCount, PerPerson: d.PerPerson, Members: make([]dayMemberResp, 0, len(d.Members))}
	for _, m := range d.Members {
		out.Members = append(out.Members, dayMemberResp{ID: m.ID, DisplayName: m.DisplayName, IsMe: m.IsMe, Present: m.Present, Share: m.Share})
	}
	return out
}

type summaryResp struct {
	Period struct {
		Month        string `json:"month"`
		StartDate    string `json:"startDate"`
		EndDate      string `json:"endDate"`
		EditableFrom string `json:"editableFrom"`
	} `json:"period"`
	Status struct {
		Available int64 `json:"available"`
		Spent     int64 `json:"spent"`
		Over      int64 `json:"over"`
		Left      int64 `json:"left"`
	} `json:"status"`
	Month struct {
		Spent  int64 `json:"spent"`
		TopUps int64 `json:"topUps"`
	} `json:"month"`
	Me struct {
		YourCost  int64 `json:"yourCost"`
		PaidIn    int64 `json:"paidIn"`
		OverBy    int64 `json:"overBy"`
		Credit    int64 `json:"credit"`
		MonthCost int64 `json:"monthCost"`
	} `json:"me"`
	Days      []dayTotalResp `json:"days"`
	LastReset *resetResp     `json:"lastReset"`
}

type dayTotalResp struct {
	Date  string `json:"date"`
	Total int64  `json:"total"`
	Count int    `json:"count"`
}

type resetResp struct {
	Date string `json:"date"`
	Left int64  `json:"left"`
	Over int64  `json:"over"`
	Note string `json:"note"`
}

func toSummary(s usecase.SummaryView) summaryResp {
	var r summaryResp
	r.Period.Month, r.Period.StartDate, r.Period.EndDate, r.Period.EditableFrom = s.Period.Month, s.Period.StartDate, s.Period.EndDate, s.Period.EditableFrom
	r.Status.Available, r.Status.Spent, r.Status.Over, r.Status.Left = s.Status.Available, s.Status.Spent, s.Status.Over, s.Status.Left
	r.Month.Spent, r.Month.TopUps = s.Month.Spent, s.Month.TopUps
	r.Me.YourCost, r.Me.PaidIn, r.Me.OverBy, r.Me.Credit, r.Me.MonthCost = s.Me.YourCost, s.Me.PaidIn, s.Me.OverBy, s.Me.Credit, s.Me.MonthCost
	r.Days = make([]dayTotalResp, 0, len(s.Days))
	for _, d := range s.Days {
		r.Days = append(r.Days, dayTotalResp{Date: d.Date, Total: d.Total, Count: d.Count})
	}
	if s.LastReset != nil {
		r.LastReset = &resetResp{Date: s.LastReset.Date, Left: s.LastReset.Left, Over: s.LastReset.Over, Note: s.LastReset.Note}
	}
	return r
}

// ---- handlers ----

func createdStatus(created bool) int {
	if created {
		return nethttp.StatusCreated
	}
	return nethttp.StatusOK // a replay of the same id and body
}

func (h *Handler) createExpense(c *echo.Context) error {
	var req createExpenseReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	r, err := h.svc.CreateExpense(c.Request().Context(), httpx.UserID(c), c.Param("id"), usecase.ExpenseInput{
		ID: req.ID, Amount: req.Amount, FundingSource: req.FundingSource, PayerID: req.PayerID, Date: req.Date, Note: req.Note})
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, createdStatus(r.Created), map[string]any{"expense": toExpense(r.Expense), "summary": toSummary(r.Summary)})
}

func (h *Handler) updateExpense(c *echo.Context) error {
	var req updateExpenseReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	r, err := h.svc.UpdateExpense(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("expenseId"), usecase.ExpenseInput{
		Version: req.Version, Amount: req.Amount, FundingSource: req.FundingSource, PayerID: req.PayerID, Date: req.Date, Note: req.Note})
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"expense": toExpense(r.Expense), "summary": toSummary(r.Summary)})
}

func (h *Handler) deleteExpense(c *echo.Context) error {
	return h.setDeleted(c, true)
}

func (h *Handler) restoreExpense(c *echo.Context) error {
	return h.setDeleted(c, false)
}

func (h *Handler) setDeleted(c *echo.Context, deleted bool) error {
	var req versionReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	var (
		r   usecase.ExpenseResult
		err error
	)
	if deleted {
		r, err = h.svc.DeleteExpense(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("expenseId"), req.Version)
	} else {
		r, err = h.svc.RestoreExpense(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("expenseId"), req.Version)
	}
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"expense": toExpense(r.Expense), "summary": toSummary(r.Summary)})
}

func (h *Handler) recordTopUp(c *echo.Context) error {
	var req topUpReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	r, err := h.svc.RecordTopUp(c.Request().Context(), httpx.UserID(c), c.Param("id"),
		usecase.TopUpInput{ID: req.ID, MemberID: req.MemberID, Amount: req.Amount, Date: req.Date})
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, createdStatus(r.Created), map[string]any{
		"topUp":   topUpResp{ID: r.TopUp.ID, Member: toPerson(r.TopUp.Member), Amount: r.TopUp.Amount, Date: r.TopUp.Date, RecordedBy: toPerson(r.TopUp.RecordedBy)},
		"summary": toSummary(r.Summary)})
}

func (h *Handler) setAttendance(c *echo.Context) error {
	var req attendanceReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	r, err := h.svc.SetAttendance(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("date"), req.MemberID, *req.Present)
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"day": toDay(r.Day), "summary": toSummary(r.Summary)})
}

// ---- activity log ----

type activityItemResp struct {
	ID     string     `json:"id"`
	Actor  personResp `json:"actor"`
	Action string     `json:"action"`
	At     string     `json:"at"`
}

type activityResp struct {
	Items      []activityItemResp `json:"items"`
	NextCursor *string            `json:"nextCursor"`
}

func toActivity(r usecase.ActivityResult) activityResp {
	out := activityResp{Items: make([]activityItemResp, 0, len(r.Items))}
	for _, it := range r.Items {
		out.Items = append(out.Items, activityItemResp{ID: it.ID, Actor: toPerson(it.Actor), Action: it.Action, At: it.At})
	}
	if r.NextCursor != "" {
		out.NextCursor = &r.NextCursor
	}
	return out
}

// parseLimit reads ?limit=. An absent or empty value is 0, the default. Anything else must be 1 to 50.
func parseLimit(raw string) (int, *domain.Error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > domain.ActivityMaxLimit {
		return 0, domain.Validation(map[string]string{"limit": "invalid"})
	}
	return n, nil
}

// activity is GET /v1/spaces/:id/activity?limit=&cursor=. Any active member may read it.
func (h *Handler) activity(c *echo.Context) error {
	limit, perr := parseLimit(c.QueryParam("limit"))
	if perr != nil {
		return mapError(perr)
	}
	r, err := h.svc.Activity(c.Request().Context(), httpx.UserID(c), c.Param("id"), limit, c.QueryParam("cursor"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, toActivity(r))
}

// ---- reads (step 4) ----

func (h *Handler) summary(c *echo.Context) error {
	r, err := h.svc.Summary(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("month"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, toSummary(r))
}

type memberResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Role        string `json:"role"`
	IsMe        bool   `json:"isMe"`
	Share       int64  `json:"share"`
	MonthShare  int64  `json:"monthShare"`
	PaidIn      int64  `json:"paidIn"`
	Balance     int64  `json:"balance"`
}

func (h *Handler) members(c *echo.Context) error {
	r, err := h.svc.Members(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("month"))
	if err != nil {
		return mapError(err)
	}
	items := make([]memberResp, 0, len(r))
	for _, m := range r {
		items = append(items, memberResp{ID: m.ID, DisplayName: m.DisplayName, Role: m.Role, IsMe: m.IsMe, Share: m.Share,
			MonthShare: m.MonthShare, PaidIn: m.PaidIn, Balance: m.Balance})
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items})
}

func (h *Handler) expenses(c *echo.Context) error {
	r, err := h.svc.Expenses(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("date"))
	if err != nil {
		return mapError(err)
	}
	items := make([]expenseResp, 0, len(r))
	for _, e := range r {
		items = append(items, toExpense(e))
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items})
}

func (h *Handler) topUps(c *echo.Context) error {
	r, err := h.svc.TopUps(c.Request().Context(), httpx.UserID(c), c.Param("id"))
	if err != nil {
		return mapError(err)
	}
	items := make([]topUpResp, 0, len(r))
	for _, t := range r {
		items = append(items, topUpResp{ID: t.ID, Member: toPerson(t.Member), Amount: t.Amount, Date: t.Date, RecordedBy: toPerson(t.RecordedBy)})
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items})
}

func (h *Handler) day(c *echo.Context) error {
	r, err := h.svc.Day(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("date"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"day": toDay(r)})
}

func (h *Handler) days(c *echo.Context) error {
	r, err := h.svc.Days(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("from"), c.QueryParam("to"), c.QueryParam("payerId"))
	if err != nil {
		return mapError(err)
	}
	items := make([]dayTotalResp, 0, len(r.Items))
	for _, d := range r.Items {
		items = append(items, dayTotalResp{Date: d.Date, Total: d.Total, Count: d.Count})
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items, "total": r.Total})
}

type historyRowResp struct {
	Key          string `json:"key"`
	Group        string `json:"group"`
	StartDate    string `json:"startDate"`
	EndDate      string `json:"endDate"`
	Spent        int64  `json:"spent"`
	TopUps       int64  `json:"topUps"`
	ExpenseCount int    `json:"expenseCount"`
}

type historyResp struct {
	Items      []historyRowResp `json:"items"`
	NextCursor *string          `json:"nextCursor"`
	Total      struct {
		Spent        int64 `json:"spent"`
		TopUps       int64 `json:"topUps"`
		ExpenseCount int   `json:"expenseCount"`
	} `json:"total"`
	Resets []resetResp `json:"resets"`
}

func toHistory(r usecase.HistoryResult) historyResp {
	out := historyResp{Items: make([]historyRowResp, 0, len(r.Items)), Resets: make([]resetResp, 0, len(r.Resets))}
	for _, it := range r.Items {
		out.Items = append(out.Items, historyRowResp{Key: it.Key, Group: it.Group, StartDate: it.StartDate, EndDate: it.EndDate,
			Spent: it.Spent, TopUps: it.TopUps, ExpenseCount: it.ExpenseCount})
	}
	if r.NextCursor != "" {
		out.NextCursor = &r.NextCursor
	}
	out.Total.Spent, out.Total.TopUps, out.Total.ExpenseCount = r.Total.Spent, r.Total.TopUps, r.Total.ExpenseCount
	for _, x := range r.Resets {
		out.Resets = append(out.Resets, resetResp{Date: x.Date, Left: x.Left, Over: x.Over, Note: x.Note})
	}
	return out
}

func (h *Handler) history(c *echo.Context) error {
	r, err := h.svc.History(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("from"), c.QueryParam("to"),
		c.QueryParam("group"), c.QueryParam("cursor"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, toHistory(r))
}

// ---- reset (step 5) ----

type resetReq struct {
	ConfirmName string `json:"confirmName"`
	Note        string `json:"note" validate:"omitempty,max=2000"`
}

// reset is POST /v1/spaces/:id/reset, Owner only. 200 { lastReset, summary }.
func (h *Handler) reset(c *echo.Context) error {
	var req resetReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	r, err := h.svc.Reset(c.Request().Context(), httpx.UserID(c), c.Param("id"), usecase.ResetInput{ConfirmName: req.ConfirmName, Note: req.Note})
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{
		"lastReset": resetResp{Date: r.LastReset.Date, Left: r.LastReset.Left, Over: r.LastReset.Over, Note: r.LastReset.Note},
		"summary":   toSummary(r.Summary)})
}
