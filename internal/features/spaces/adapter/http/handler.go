// Package http holds the Echo handlers and DTOs for Spaces and invites.
package http

import (
	nethttp "net/http"
	"net/netip"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/spaces/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

type Handler struct{ svc *usecase.Service }

func New(svc *usecase.Service) *Handler { return &Handler{svc: svc} }

// Register mounts the routes. auth is the access-token middleware. It is attached per route (not with a
// group) so unknown paths and wrong methods still get the plain 404 and 405 envelopes.
func (h *Handler) Register(e *echo.Echo, auth echo.MiddlewareFunc) {
	e.GET("/v1/spaces", h.list, auth)
	e.POST("/v1/spaces", h.create, auth)
	e.GET("/v1/spaces/:id", h.get, auth)
	e.POST("/v1/spaces/:id/rename", h.rename, auth)
	e.POST("/v1/spaces/:id/members/:memberId/role", h.role, auth)
	e.GET("/v1/spaces/:id/delete-check", h.deleteCheck, auth)
	e.POST("/v1/spaces/:id/leave", h.leave, auth)
	e.POST("/v1/spaces/:id/invites", h.createInvite, auth)
	e.POST("/v1/spaces/:id/invites/:inviteId/revoke", h.revokeInvite, auth)
	e.POST("/v1/invites/preview", h.preview, auth)
	e.POST("/v1/invites/accept", h.accept, auth)
}

// ---- DTOs ----

type createReq struct {
	ID       string `json:"id" validate:"omitempty,max=64"`
	Name     string `json:"name" validate:"required,max=400"`
	Currency string `json:"currency" validate:"omitempty,max=8"`
	Timezone string `json:"timezone" validate:"omitempty,max=64"`
}

type inviteReq struct {
	ExpiresIn *int `json:"expiresIn"`
	MaxUses   *int `json:"maxUses"`
}

type renameReq struct {
	Name string `json:"name" validate:"required,max=400"`
}

type roleReq struct {
	Role string `json:"role" validate:"required,max=32"`
}

type tokenReq struct {
	Token string `json:"token" validate:"required,max=256"`
}

type spaceResp struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Currency    string `json:"currency"`
	Timezone    string `json:"timezone"`
	Role        string `json:"role"`
	MemberCount int    `json:"memberCount"`
	JoinedAt    string `json:"joinedAt"`
	CreatedAt   string `json:"createdAt"`
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toSpace(s domain.Space) spaceResp {
	return spaceResp{ID: s.ID, Name: s.Name, Currency: s.Currency, Timezone: s.Timezone,
		Role: string(s.Role), MemberCount: s.MemberCount, JoinedAt: rfc3339(s.JoinedAt), CreatedAt: rfc3339(s.CreatedAt)}
}

type inviteResp struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	Link      string `json:"link"`
	ExpiresAt string `json:"expiresAt"`
	MaxUses   *int   `json:"maxUses"`
}

func meta(c *echo.Context) usecase.Meta { return usecase.Meta{IP: limitKey(c.RealIP())} }

// limitKey is the per-IP rate limit subject: IPv4 as is, IPv6 reduced to its /64 so one client with a
// whole prefix cannot rotate addresses past the limit. An address that does not parse is kept as is.
func limitKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is6() {
		return netip.PrefixFrom(a, 64).Masked().String()
	}
	return a.String()
}

// ---- handlers ----

func (h *Handler) list(c *echo.Context) error {
	spaces, err := h.svc.ListSpaces(c.Request().Context(), httpx.UserID(c))
	if err != nil {
		return mapError(err)
	}
	items := make([]spaceResp, 0, len(spaces))
	for _, s := range spaces {
		items = append(items, toSpace(s))
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"items": items})
}

func (h *Handler) create(c *echo.Context) error {
	var req createReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	sp, created, err := h.svc.CreateSpace(c.Request().Context(), httpx.UserID(c),
		usecase.CreateInput{ID: req.ID, Name: req.Name, Currency: req.Currency, Timezone: req.Timezone}, meta(c))
	if err != nil {
		return mapError(err)
	}
	status := nethttp.StatusOK // a replay of the same id and body
	if created {
		status = nethttp.StatusCreated
	}
	return httpx.OK(c, status, map[string]any{"space": toSpace(sp)})
}

func (h *Handler) get(c *echo.Context) error {
	sp, err := h.svc.GetSpace(c.Request().Context(), httpx.UserID(c), c.Param("id"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"space": toSpace(sp)})
}

func (h *Handler) createInvite(c *echo.Context) error {
	var req inviteReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	inv, err := h.svc.CreateInvite(c.Request().Context(), httpx.UserID(c), c.Param("id"),
		usecase.InviteInput{ExpiresIn: req.ExpiresIn, MaxUses: req.MaxUses}, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusCreated, map[string]any{"invite": inviteResp{
		ID: inv.ID, Token: inv.Token, Link: inv.Link(), ExpiresAt: rfc3339(inv.ExpiresAt), MaxUses: inv.MaxUses}})
}

func (h *Handler) revokeInvite(c *echo.Context) error {
	var req struct{}
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	if err := h.svc.RevokeInvite(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("inviteId")); err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, struct{}{})
}

func (h *Handler) preview(c *echo.Context) error {
	var req tokenReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	p, err := h.svc.PreviewInvite(c.Request().Context(), httpx.UserID(c), req.Token, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{
		"space":         map[string]any{"name": p.SpaceName, "memberCount": p.MemberCount},
		"expiresAt":     rfc3339(p.ExpiresAt),
		"alreadyMember": p.AlreadyMember,
	})
}

func (h *Handler) accept(c *echo.Context) error {
	var req tokenReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	a, err := h.svc.AcceptInvite(c.Request().Context(), httpx.UserID(c), req.Token, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"space": toSpace(a.Space), "alreadyMember": a.AlreadyMember})
}

func (h *Handler) rename(c *echo.Context) error {
	var req renameReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	sp, err := h.svc.RenameSpace(c.Request().Context(), httpx.UserID(c), c.Param("id"), req.Name)
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"space": toSpace(sp)})
}

type memberResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Role        string `json:"role"`
	IsMe        bool   `json:"isMe"`
	Share       int64  `json:"share"`
	PaidIn      int64  `json:"paidIn"`
	Balance     int64  `json:"balance"`
	MonthShare  int64  `json:"monthShare"`
}

func (h *Handler) role(c *echo.Context) error {
	var req roleReq
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	m, err := h.svc.ChangeRole(c.Request().Context(), httpx.UserID(c), c.Param("id"), c.Param("memberId"), req.Role)
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"member": memberResp{ID: m.ID, DisplayName: m.DisplayName, Role: string(m.Role), IsMe: m.IsMe,
		Share: m.Share, PaidIn: m.PaidIn, Balance: m.Balance, MonthShare: m.MonthShare}})
}

func (h *Handler) deleteCheck(c *echo.Context) error {
	reasons, err := h.svc.DeleteCheck(c.Request().Context(), httpx.UserID(c), c.Param("id"))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]any{"allowed": len(reasons) == 0, "reasons": reasons})
}

func (h *Handler) leave(c *echo.Context) error {
	var req struct{}
	if err := httpx.Bind(c, &req); err != nil {
		return err
	}
	if err := h.svc.Leave(c.Request().Context(), httpx.UserID(c), c.Param("id")); err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, struct{}{})
}
