// Package http holds the Echo handlers and DTOs for auth.
package http

import (
	nethttp "net/http"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/domain"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/usecase"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/httpx"
)

type Handler struct{ svc *usecase.Service }

func New(svc *usecase.Service) *Handler { return &Handler{svc: svc} }

// Register mounts the routes under /v1/auth.
func (h *Handler) Register(e *echo.Echo) {
	g := e.Group("/v1/auth")
	g.POST("/register/start", h.registerStart)
	g.POST("/register/verify", h.registerVerify)
	g.POST("/register/complete", h.registerComplete)
	g.POST("/login", h.login)
	g.POST("/password/forgot", h.passwordForgot)
	g.POST("/password/verify", h.passwordVerify)
	g.POST("/password/reset", h.passwordReset)
	g.POST("/token/refresh", h.refresh)
	g.POST("/logout", h.logout)
}

// ---- DTOs ----

type emailReq struct {
	Email string `json:"email" validate:"required,max=254"`
}
type verifyReq struct {
	Email string `json:"email" validate:"required,max=254"`
	OTP   string `json:"otp" validate:"required,max=16"`
}
type completeReq struct {
	RegistrationToken string `json:"registrationToken" validate:"required,max=256"`
	DisplayName       string `json:"displayName" validate:"required,max=400"`
	Password          string `json:"password" validate:"required,max=512"`
	Language          string `json:"language" validate:"required,max=8"`
}
type loginReq struct {
	Email    string `json:"email" validate:"required,max=254"`
	Password string `json:"password" validate:"required,max=512"`
}
type resetReq struct {
	ResetToken  string `json:"resetToken" validate:"required,max=256"`
	NewPassword string `json:"newPassword" validate:"required,max=512"`
}
type refreshReq struct {
	RefreshToken string `json:"refreshToken" validate:"required,max=256"`
}

type challengeResp struct {
	ExpiresIn   int `json:"expiresIn"`
	ResendAfter int `json:"resendAfter"`
}
type userResp struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Language    string `json:"language"`
}
type sessionResp struct {
	AccessToken  string   `json:"accessToken"`
	RefreshToken string   `json:"refreshToken"`
	ExpiresIn    int      `json:"expiresIn"`
	User         userResp `json:"user"`
}

func toSession(s usecase.Session) sessionResp {
	return sessionResp{AccessToken: s.AccessToken, RefreshToken: s.RefreshToken, ExpiresIn: s.ExpiresIn,
		User: userResp{ID: s.User.ID, DisplayName: s.User.DisplayName, Language: string(s.User.Language)}}
}

// meta builds the request context. The IP is used for rate limits only.
func meta(c *echo.Context) usecase.Meta {
	return usecase.Meta{IP: c.RealIP(), Language: acceptLanguage(c.Request().Header.Get("Accept-Language"))}
}

// acceptLanguage picks my, en or vi from the header, default en.
func acceptLanguage(h string) domain.Language {
	if len(h) > 200 {
		h = h[:200]
	}
	for _, part := range strings.Split(h, ",") {
		tag := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		tag = strings.SplitN(tag, "-", 2)[0]
		if l, ok := domain.ParseLanguage(tag); ok {
			return l
		}
	}
	return domain.LangEn
}

// ---- handlers ----

func (h *Handler) registerStart(c *echo.Context) error {
	var in emailReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	ch, err := h.svc.StartRegistration(c.Request().Context(), in.Email, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, challengeResp{ch.ExpiresIn, ch.ResendAfter})
}

func (h *Handler) registerVerify(c *echo.Context) error {
	var in verifyReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	tok, err := h.svc.VerifyRegistration(c.Request().Context(), in.Email, in.OTP, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]string{"registrationToken": tok})
}

func (h *Handler) registerComplete(c *echo.Context) error {
	var in completeReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	s, err := h.svc.CompleteRegistration(c.Request().Context(), usecase.CompleteInput{
		RegistrationToken: in.RegistrationToken, DisplayName: in.DisplayName, Password: in.Password, Language: in.Language,
	}, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusCreated, toSession(s))
}

func (h *Handler) login(c *echo.Context) error {
	var in loginReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	s, err := h.svc.Login(c.Request().Context(), in.Email, in.Password, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, toSession(s))
}

func (h *Handler) passwordForgot(c *echo.Context) error {
	var in emailReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	ch, err := h.svc.StartPasswordReset(c.Request().Context(), in.Email, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, challengeResp{ch.ExpiresIn, ch.ResendAfter})
}

func (h *Handler) passwordVerify(c *echo.Context) error {
	var in verifyReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	tok, err := h.svc.VerifyPasswordReset(c.Request().Context(), in.Email, in.OTP, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, map[string]string{"resetToken": tok})
}

func (h *Handler) passwordReset(c *echo.Context) error {
	var in resetReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	if err := h.svc.ResetPassword(c.Request().Context(), in.ResetToken, in.NewPassword, meta(c)); err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, struct{}{})
}

func (h *Handler) refresh(c *echo.Context) error {
	var in refreshReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	s, err := h.svc.Refresh(c.Request().Context(), in.RefreshToken, meta(c))
	if err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, toSession(s))
}

func (h *Handler) logout(c *echo.Context) error {
	var in refreshReq
	if err := httpx.Bind(c, &in); err != nil {
		return err
	}
	if err := h.svc.Logout(c.Request().Context(), in.RefreshToken, meta(c)); err != nil {
		return mapError(err)
	}
	return httpx.OK(c, nethttp.StatusOK, struct{}{})
}

// RequireAuth is the middleware for protected routes. It validates the access token and the
// session, then puts the user id in the request context (httpx.UserID).
func (h *Handler) RequireAuth() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			uid, err := h.svc.Authenticate(c.Request().Context(), c.Request().Header.Get("Authorization"))
			if err != nil {
				return mapError(err)
			}
			httpx.SetUserID(c, uid)
			return next(c)
		}
	}
}
