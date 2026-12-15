// Package http holds the Echo handlers and DTOs for requests.
package http

import (
	nethttp "net/http"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/requests/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

type Handler struct{ svc *usecase.Service }

func New(svc *usecase.Service) *Handler { return &Handler{svc: svc} }

// Register mounts the routes. auth is the access-token middleware, attached per route so unknown paths and wrong
// methods still get the plain 404 and 405 envelopes.
func (h *Handler) Register(e *echo.Echo, auth echo.MiddlewareFunc) {
	e.POST("/v1/spaces/:id/requests", h.create, auth)
	e.GET("/v1/spaces/:id/requests", h.list, auth)
	e.POST("/v1/spaces/:id/requests/:requestId/approve", h.vote(domain.VoteApprove), auth)
	e.POST("/v1/spaces/:id/requests/:requestId/reject", h.vote(domain.VoteReject), auth)
	e.POST("/v1/spaces/:id/requests/:requestId/cancel", h.cancel, auth)
	e.GET("/v1/requests/open-count", h.openCount, auth)
}

type createReq struct {
	ID              string `json:"id" validate:"required,max=64"`
	Type            string `json:"type" validate:"required,max=32"`
	TargetMemberID  string `json:"targetMemberId" validate:"omitempty,max=64"`
	ConfirmName     string `json:"confirmName" validate:"omitempty,max=400"`
	TargetExpenseID string `json:"targetExpenseId" validate:"omitempty,max=64"`
	Version         int    `json:"version"`
}

type personResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// requestResp is the Request of features/spaces/spec.md Slice 4. targetExpenseId is an addition for expense_delete.
type requestResp struct {
	ID              string      `json:"id"`
	Type            string      `json:"type"`
	Status          string      `json:"status"`
	RequestedBy     personResp  `json:"requestedBy"`
	Target          *personResp `json:"target"`
	TargetExpenseID *string     `json:"targetExpenseId,omitempty"` // only for expense_delete, omitted otherwise
	TargetExpense   *briefResp  `json:"targetExpense,omitempty"`   // only for expense_delete, names what it deletes
	CreatedAt       string      `json:"createdAt"`
	ExpiresAt       string      `json:"expiresAt"`
	Approvals       int         `json:"approvals"`
	Needed          int         `json:"needed"`
	MyVote          string      `json:"myVote"`
	CanVote         bool        `json:"canVote"`
	CanCancel       bool        `json:"canCancel"`
	Reason          *string     `json:"reason"`
}

type briefResp struct {
	Date   string  `json:"date"`
	Amount int64   `json:"amount"`
	Note   *string `json:"note"`
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toResp(v usecase.View) requestResp {
	r := requestResp{ID: v.ID, Type: string(v.Type), Status: string(v.Status), RequestedBy: personResp(v.RequestedBy),
		CreatedAt: rfc3339(v.CreatedAt), ExpiresAt: rfc3339(v.ExpiresAt), Approvals: v.Approvals, Needed: v.Needed,
		MyVote: v.MyVote, CanVote: v.CanVote, CanCancel: v.CanCancel}
	if v.Target != nil {
		p := personResp(*v.Target)
		r.Target = &p
	}
	if v.TargetExpenseID != "" {
		id := v.TargetExpenseID
		r.TargetExpenseID = &id
	}
	if v.TargetExpense != nil {
		b := briefResp{Date: v.TargetExpense.Date, Amount: v.TargetExpense.Amount}
		if v.TargetExpense.Note != "" {
			n := v.TargetExpense.Note
			b.Note = &n
		}
		r.TargetExpense = &b
	}
	if v.Reason != "" {
		reason := v.Reason
		r.Reason = &reason
	}
	return r
}

func (h *Handler) create(c *echo.Context) error {
	var req createReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	res, err := h.svc.Create(c.Request().Context(), httpx.UserID(c), c.Param("id"), usecase.CreateInput{ID: req.ID, Type: req.Type,
		TargetMemberID: req.TargetMemberID, ConfirmName: req.ConfirmName, TargetExpenseID: req.TargetExpenseID, Version: req.Version})
	if err != nil {
		return mapError(err)
	}
	status := nethttp.StatusOK // a replay of the same id and body
	if res.Created {
		status = nethttp.StatusCreated
	}
	return httpx.OK(c, status, map[string]any{"request": toResp(res.View)})
}

func (h *Handler) list(c *echo.Context) error {
	views, err := h.svc.List(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.QueryParam("status"))
	if err != nil {
		return mapError(err)
	}
	items := make([]requestResp, 0, len(views))
	for _, v := range views {
		items = append(items, toResp(v))
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items})
}

func (h *Handler) vote(v domain.Vote) echo.HandlerFunc {
	return func(c *echo.Context) error {
		var req struct{}
		if err := httpx.Bind(c, &req); err != nil {
			return err
		}
		view, err := h.svc.Vote(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("requestId"), v)
		if err != nil {
			return mapError(err)
		}
		return httpx.OK(c, nethttp.StatusOK, map[string]any{"request": toResp(view)})
	}
}

func (h *Handler) cancel(c *echo.Context) error {
	var req struct{}
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	view, err := h.svc.Cancel(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("requestId"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"request": toResp(view)})
}

func (h *Handler) openCount(c *echo.Context) error {
	n, err := h.svc.OpenCount(c.Request().Context(), httpx.UserID(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"count": n})
}
