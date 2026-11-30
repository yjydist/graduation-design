package workbench

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"grad/platform/core/domain/auth"
	"grad/platform/internal/httpx"
	preg "grad/protocol/registry"
)

const csrfHeader = "X-CSRF-Token"

type principalHandler func(http.ResponseWriter, *http.Request, auth.Principal)

func (s *Server) cookieName() string {
	return "__Host-grad-workbench-" + strings.ToLower(s.cfg.DomainID)
}

func (s *Server) sessionCookie(value string, expires time.Time, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     s.cookieName(),
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

func (s *Server) requestToken(r *http.Request) string {
	cookies := r.CookiesNamed(s.cookieName())
	if len(cookies) != 1 {
		return ""
	}
	token := cookies[0].Value
	if !auth.ValidSessionToken(token) {
		return ""
	}
	return token
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeError(w, r, "CSRF_INVALID", "cross-site login forbidden")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	if !auth.ValidUsername(input.Username) || !auth.ValidPassword(input.Password) {
		writeError(w, r, "LOGIN_FAILED", "invalid username or password")
		return
	}
	token, principal, expires, err := s.cfg.Sessions.Login(r.Context(), input.Username, input.Password, s.requestToken(r))
	if errors.Is(err, auth.ErrLoginFailed) || preg.CodeOf(err) == preg.ErrCodeIdentityManagementForbidden {
		writeError(w, r, "LOGIN_FAILED", "invalid username or password")
		return
	}
	if err != nil {
		writeError(w, r, preg.ErrCodeStateUnavailable, "session service unavailable")
		return
	}
	http.SetCookie(w, s.sessionCookie(token, expires, int(auth.SessionLifetime/time.Second)))
	httpx.WriteJSON(w, http.StatusOK, auth.BuildSessionView(principal, token))
}

func (s *Server) authenticated(role auth.Role, next principalHandler) http.HandlerFunc {
	return s.sessionHandler(role, next, true)
}

func (s *Server) sessionHandler(role auth.Role, next principalHandler, verify bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := s.requestToken(r)
		if token == "" {
			writeError(w, r, "SESSION_REQUIRED", "active local session required")
			return
		}
		principal, err := s.cfg.Sessions.Authenticate(r.Context(), token)
		if errors.Is(err, auth.ErrSessionRequired) {
			writeError(w, r, "SESSION_REQUIRED", "active local session required")
			return
		}
		if err != nil {
			writeError(w, r, preg.ErrCodeStateUnavailable, "session service unavailable")
			return
		}
		if role != "" && principal.Role != role {
			writeError(w, r, preg.ErrCodeIdentityManagementForbidden, "account role cannot perform this operation")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			!auth.VerifyCSRF(token, r.Header.Get(csrfHeader)) {
			writeError(w, r, "CSRF_INVALID", "valid CSRF token required")
			return
		}
		if verify {
			if err := s.cfg.Authority.VerifyPrincipal(r.Context(), principal); err != nil {
				httpx.WriteDomainError(w, r, err)
				return
			}
		}
		next(w, r, principal)
	}
}

func (s *Server) currentSession(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	httpx.WriteJSON(w, http.StatusOK, auth.BuildSessionView(principal, s.requestToken(r)))
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if err := s.cfg.Sessions.Logout(r.Context(), s.requestToken(r)); err != nil {
		writeError(w, r, preg.ErrCodeStateUnavailable, "session service unavailable")
		return
	}
	http.SetCookie(w, s.sessionCookie("", time.Unix(1, 0).UTC(), -1))
	w.WriteHeader(http.StatusNoContent)
}
